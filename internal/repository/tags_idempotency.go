package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/drewangeloff/vostros/internal/model"
)

const MaxTagsPerPost = 5

var (
	ErrIdempotencyConflict = errors.New("idempotency key already used with different request payload")
	validTagPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	inlineURLStripPattern  = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)
	inlineTagPattern       = regexp.MustCompile(`(^|[\s(\[{,:;!?])#([a-zA-Z0-9][a-zA-Z0-9-]{0,31})\b`)
)

// NormalizeTag lowercases and validates a single topic tag slug (1-32 chars: a-z, 0-9, hyphen; must contain a letter and not end with '-').
func NormalizeTag(raw string) (string, bool) {
	t := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
	if !validTagPattern.MatchString(t) || strings.HasSuffix(t, "-") || !strings.ContainsAny(t, "abcdefghijklmnopqrstuvwxyz") {
		return "", false
	}
	return t, true
}

// ExtractTags merges explicit tags and inline #hashtags from content, validating and deduplicating them.
func ExtractTags(content string, explicit []string) ([]string, error) {
	seen := make(map[string]bool, MaxTagsPerPost)
	result := make([]string, 0, len(explicit))
	for _, raw := range explicit {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		norm, ok := NormalizeTag(raw)
		if !ok {
			return nil, fmt.Errorf("invalid tag %q: use 1-32 lowercase letters, digits, or hyphens", raw)
		}
		if !seen[norm] {
			if len(result) >= MaxTagsPerPost {
				return nil, fmt.Errorf("at most %d tags allowed per post", MaxTagsPerPost)
			}
			seen[norm] = true
			result = append(result, norm)
		}
	}
	// Strip URLs before scanning inline #tags so URL fragments (#reply) are never treated as tags.
	withoutURLs := inlineURLStripPattern.ReplaceAllString(content, " ")
	for _, match := range inlineTagPattern.FindAllStringSubmatch(withoutURLs, -1) {
		norm, ok := NormalizeTag(match[2])
		if !ok || seen[norm] {
			continue
		}
		if len(result) >= MaxTagsPerPost {
			break
		}
		seen[norm] = true
		result = append(result, norm)
	}
	return result, nil
}

// CreatePostIdempotent creates a post (and its tags/outbox/notifications) atomically.
// When keyHash is non-empty, duplicate requests with the same (user_id, key_hash) within 24 hours
// return the existing post (replayed=true) if requestHash matches, or ErrIdempotencyConflict otherwise.
func (r *PostgresRepo) CreatePostIdempotent(ctx context.Context, post *model.Post, keyHash, requestHash string) (*model.Post, bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)

	if keyHash != "" {
		// Serialize concurrent retries sharing the exact same (user_id, key_hash).
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, post.UserID, keyHash); err != nil {
			return nil, false, err
		}
		var existingReqHash, existingPostID string
		var createdAt time.Time
		err = tx.QueryRow(ctx, `
			SELECT request_hash, post_id, created_at
			FROM idempotency_keys
			WHERE user_id = $1 AND key_hash = $2
		`, post.UserID, keyHash).Scan(&existingReqHash, &existingPostID, &createdAt)
		if err == nil {
			if time.Since(createdAt) < 24*time.Hour {
				if existingReqHash != requestHash {
					return nil, false, ErrIdempotencyConflict
				}
				existing := &model.Post{User: &model.User{}}
				err = tx.QueryRow(ctx, `SELECT `+postColumns+` FROM tweets t JOIN users u ON u.id=t.user_id WHERE t.id=$1`, existingPostID).Scan(postDest(existing)...)
				if err != nil {
					return nil, false, err
				}
				if err := tx.Commit(ctx); err != nil {
					return nil, false, err
				}
				return existing, true, nil
			}
			// Expired (>24h): clear stale key before inserting replacement.
			if _, err = tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE user_id = $1 AND key_hash = $2`, post.UserID, keyHash); err != nil {
				return nil, false, err
			}
		} else if err != pgx.ErrNoRows {
			return nil, false, err
		}
	}

	if post.Kind == "" {
		post.Kind = "post"
	}
	var parentOwner, threadOwner string
	if post.ParentID != "" {
		err = tx.QueryRow(ctx, `SELECT user_id, COALESCE(thread_id, id) FROM tweets
            WHERE id=$1 AND status='visible' FOR SHARE`, post.ParentID).Scan(&parentOwner, &post.ThreadID)
		if err == pgx.ErrNoRows {
			return nil, false, ErrPostUnavailable
		}
		if err != nil {
			return nil, false, err
		}
		err = tx.QueryRow(ctx, `SELECT user_id FROM tweets WHERE id=$1 AND status='visible' FOR SHARE`, post.ThreadID).Scan(&threadOwner)
		if err == pgx.ErrNoRows {
			return nil, false, ErrPostUnavailable
		}
		if err != nil {
			return nil, false, err
		}
	}

	_, err = tx.Exec(ctx, `INSERT INTO tweets
        (id,user_id,content,status,created_at,kind,question_state,parent_id,thread_id)
        VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''))`,
		post.ID, post.UserID, post.Content, post.Status, post.CreatedAt, post.Kind, post.QuestionState, post.ParentID, post.ThreadID)
	if err != nil {
		return nil, false, err
	}

	for _, tag := range post.Tags {
		if _, err = tx.Exec(ctx, `INSERT INTO post_tags (post_id, tag) VALUES ($1, $2) ON CONFLICT DO NOTHING`, post.ID, tag); err != nil {
			return nil, false, err
		}
	}

	if post.ParentID == "" {
		payload, _ := json.Marshal(map[string]string{"tweet_id": post.ID, "user_id": post.UserID, "created_at": post.CreatedAt.Format(time.RFC3339Nano)})
		if _, err = tx.Exec(ctx, `INSERT INTO outbox (event_type,payload) VALUES ('tweet_created',$1)`, payload); err != nil {
			return nil, false, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE user_stats SET tweet_count=tweet_count+1 WHERE user_id=$1`, post.UserID); err != nil {
		return nil, false, err
	}

	for _, recipient := range []string{parentOwner, threadOwner} {
		if recipient != "" && recipient != post.UserID {
			if _, err = tx.Exec(ctx, `INSERT INTO notifications (user_id,post_id,kind) VALUES ($1,$2,'reply') ON CONFLICT DO NOTHING`, recipient, post.ID); err != nil {
				return nil, false, err
			}
		}
	}
	names := MentionUsernames(post.Content)
	if len(names) > 0 {
		_, err = tx.Exec(ctx, `INSERT INTO notifications (user_id,post_id,kind)
            SELECT id,$1,'mention' FROM users WHERE username=ANY($2) AND id<>$3 ON CONFLICT DO NOTHING`, post.ID, names, post.UserID)
		if err != nil {
			return nil, false, err
		}
	}

	if keyHash != "" {
		_, _ = tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE user_id = $1 AND created_at < NOW() - INTERVAL '24 hours'`, post.UserID)
		if _, err = tx.Exec(ctx, `
			INSERT INTO idempotency_keys (user_id, key_hash, request_hash, post_id)
			VALUES ($1, $2, $3, $4)
		`, post.UserID, keyHash, requestHash, post.ID); err != nil {
			return nil, false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return post, false, nil
}

func (r *PostgresRepo) SetPostTags(ctx context.Context, id, ownerID string, tags []string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var found string
	err = tx.QueryRow(ctx, `SELECT id FROM tweets WHERE id=$1 AND user_id=$2 AND status='visible' FOR UPDATE`, id, ownerID).Scan(&found)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM post_tags WHERE post_id=$1`, id); err != nil {
		return false, err
	}
	for _, tag := range tags {
		if _, err = tx.Exec(ctx, `INSERT INTO post_tags (post_id, tag) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, tag); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (r *PostgresRepo) GetPostsByTag(ctx context.Context, tag, cursor string, limit int) ([]*model.Post, string, error) {
	return r.scanPostsPage(ctx, limit, `SELECT `+postColumns+`
		FROM tweets t
		JOIN users u ON u.id = t.user_id
		JOIN post_tags pt ON pt.post_id = t.id
		WHERE pt.tag = $1 AND t.status = 'visible' AND t.parent_id IS NULL
		AND ($2 = '' OR t.id < $2)
		ORDER BY t.id DESC LIMIT $3`, tag, cursor, limit+1)
}

func (r *PostgresRepo) GetQuestionsByTag(ctx context.Context, state, tag, cursor string, limit int) ([]*model.Post, string, error) {
	return r.scanPostsPage(ctx, limit, `SELECT `+postColumns+`
		FROM tweets t
		JOIN users u ON u.id = t.user_id
		JOIN post_tags pt ON pt.post_id = t.id
		WHERE pt.tag = $2 AND t.kind = 'question' AND t.status = 'visible'
		AND ($1 = 'all' OR t.question_state = $1)
		AND ($3 = '' OR t.id < $3)
		ORDER BY t.id DESC LIMIT $4`, state, tag, cursor, limit+1)
}

func (r *PostgresRepo) SearchPostsByTag(ctx context.Context, query, tag, cursor string, limit int) ([]*model.Post, string, error) {
	if strings.TrimSpace(query) == "" {
		return r.GetPostsByTag(ctx, tag, cursor, limit)
	}
	return r.scanPostsPage(ctx, limit, `SELECT `+postColumns+`
		FROM tweets t
		JOIN users u ON u.id = t.user_id
		JOIN post_tags pt ON pt.post_id = t.id
		WHERE pt.tag = $2 AND t.status = 'visible' AND `+threadVisible+`
		AND t.search_vec @@ plainto_tsquery('english', $1)
		AND ($3 = '' OR t.id < $3)
		ORDER BY t.id DESC LIMIT $4`, query, tag, cursor, limit+1)
}

func (r *PostgresRepo) ListPopularTags(ctx context.Context, limit int) ([]*model.TagSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT pt.tag, count(*) AS post_count
		FROM post_tags pt
		JOIN tweets t ON t.id = pt.post_id
		WHERE t.status = 'visible' AND t.parent_id IS NULL
		GROUP BY pt.tag
		ORDER BY post_count DESC, pt.tag ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []*model.TagSummary{}
	for rows.Next() {
		ts := &model.TagSummary{}
		if err := rows.Scan(&ts.Tag, &ts.PostCount); err != nil {
			return nil, err
		}
		tags = append(tags, ts)
	}
	return tags, rows.Err()
}

func (r *PostgresRepo) FollowTag(ctx context.Context, userID, tag string) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO tag_follows (user_id, tag) VALUES ($1, $2) ON CONFLICT DO NOTHING`, userID, tag)
	return err
}

func (r *PostgresRepo) UnfollowTag(ctx context.Context, userID, tag string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM tag_follows WHERE user_id = $1 AND tag = $2`, userID, tag)
	return err
}

func (r *PostgresRepo) IsFollowingTag(ctx context.Context, userID, tag string) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tag_follows WHERE user_id = $1 AND tag = $2)`, userID, tag).Scan(&exists)
	return exists, err
}

func (r *PostgresRepo) ListFollowedTags(ctx context.Context, userID string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT tag FROM tag_follows WHERE user_id = $1 ORDER BY tag ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}
