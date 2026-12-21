package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drewangeloff/vostros/internal/model"
)

type PostgresRepo struct {
	pool *pgxpool.Pool
}

func NewPostgres(pool *pgxpool.Pool) *PostgresRepo {
	return &PostgresRepo{pool: pool}
}

func (r *PostgresRepo) Ping(ctx context.Context) error {
	return r.pool.Ping(ctx)
}

// --- Users ---

func (r *PostgresRepo) CreateUser(ctx context.Context, user *model.User) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO users (id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, user.ID, user.Username, user.Email, user.Password, user.DisplayName, user.Bio, user.AvatarURL, user.Role, user.CreatedAt, user.UpdatedAt)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `INSERT INTO user_stats (user_id) VALUES ($1)`, user.ID)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *PostgresRepo) GetUserByID(ctx context.Context, id string) (*model.User, error) {
	return r.scanUser(r.pool.QueryRow(ctx, `SELECT id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at FROM users WHERE id = $1`, id))
}

func (r *PostgresRepo) GetUserByUsername(ctx context.Context, username string) (*model.User, error) {
	return r.scanUser(r.pool.QueryRow(ctx, `SELECT id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at FROM users WHERE username = $1`, username))
}

func (r *PostgresRepo) GetUserByUsernameInsensitive(ctx context.Context, username string) (*model.User, error) {
	return r.scanUser(r.pool.QueryRow(ctx, `SELECT id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at FROM users WHERE LOWER(username) = LOWER($1) LIMIT 1`, username))
}

func (r *PostgresRepo) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, nil
	}
	return r.scanUser(r.pool.QueryRow(ctx, `SELECT id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at FROM users WHERE LOWER(email) = $1 AND email <> '' LIMIT 1`, email))
}

func (r *PostgresRepo) HasValidAccountClaim(ctx context.Context, tokenHash string) (bool, error) {
	var valid bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM account_claims ac
			JOIN users u ON u.id = ac.user_id
			WHERE ac.token_hash = $1 AND ac.claimed_at IS NULL AND u.email = ''
		)
	`, tokenHash).Scan(&valid)
	return valid, err
}

func (r *PostgresRepo) CreateAccountClaim(ctx context.Context, userID, tokenHash string, createdAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO account_claims (user_id, token_hash, created_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO UPDATE SET token_hash = EXCLUDED.token_hash, created_at = EXCLUDED.created_at, claimed_at = NULL
	`, userID, tokenHash, createdAt)
	return err
}

func (r *PostgresRepo) ClaimAccountByCode(ctx context.Context, tokenHash, email, hashedPassword string) (*model.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var userID string
	var claimedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT user_id, claimed_at FROM account_claims WHERE token_hash = $1 FOR UPDATE`, tokenHash).Scan(&userID, &claimedAt)
	if err == pgx.ErrNoRows {
		return nil, ErrInvalidClaimCode
	}
	if err != nil {
		return nil, err
	}
	if claimedAt != nil {
		return nil, ErrInvalidClaimCode
	}
	return r.claimUserTx(ctx, tx, userID, email, hashedPassword)
}

func (r *PostgresRepo) ClaimAccountByUserID(ctx context.Context, userID, email, hashedPassword string) (*model.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	return r.claimUserTx(ctx, tx, userID, email, hashedPassword)
}

func (r *PostgresRepo) claimUserTx(ctx context.Context, tx pgx.Tx, userID, email, hashedPassword string) (*model.User, error) {
	u := &model.User{}
	err := tx.QueryRow(ctx, `
		SELECT id, username, email, password, display_name, bio, avatar_url, role, created_at, updated_at
		FROM users WHERE id = $1 FOR UPDATE
	`, userID).Scan(&u.ID, &u.Username, &u.Email, &u.Password, &u.DisplayName, &u.Bio, &u.AvatarURL, &u.Role, &u.CreatedAt, &u.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, ErrInvalidClaimCode
	}
	if err != nil {
		return nil, err
	}
	if u.Email != "" {
		return nil, ErrAccountAlreadyClaimed
	}
	email = strings.ToLower(strings.TrimSpace(email))
	var emailInUse bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE LOWER(email) = $1 AND email <> '')`, email).Scan(&emailInUse); err != nil {
		return nil, err
	}
	if emailInUse {
		return nil, ErrEmailTaken
	}
	if err := tx.QueryRow(ctx, `
		UPDATE users SET email = $1, password = $2, updated_at = NOW()
		WHERE id = $3 RETURNING updated_at
	`, email, hashedPassword, userID).Scan(&u.UpdatedAt); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE account_claims SET claimed_at = NOW() WHERE user_id = $1 AND claimed_at IS NULL`, userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	u.Email = email
	u.Password = hashedPassword
	return u, nil
}

func (r *PostgresRepo) scanUser(row pgx.Row) (*model.User, error) {
	u := &model.User{}
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.Password, &u.DisplayName, &u.Bio, &u.AvatarURL, &u.Role, &u.CreatedAt, &u.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return u, err
}

func (r *PostgresRepo) UpdateUser(ctx context.Context, user *model.User) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE users SET display_name = $1, bio = $2, updated_at = NOW() WHERE id = $3
	`, user.DisplayName, user.Bio, user.ID)
	return err
}

func (r *PostgresRepo) SearchUsers(ctx context.Context, query string, limit int) ([]*model.User, error) {
	// Escape ILIKE special characters to prevent wildcard enumeration
	escaped := escapeLike(query)
	rows, err := r.pool.Query(ctx, `
		SELECT id, username, display_name, avatar_url, bio
		FROM users WHERE username ILIKE $1 OR display_name ILIKE $1
		ORDER BY username LIMIT $2
	`, "%"+escaped+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*model.User
	for rows.Next() {
		u := &model.User{}
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarURL, &u.Bio); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (r *PostgresRepo) UpdateUserRole(ctx context.Context, userID string, role string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET role = $1, updated_at = NOW() WHERE id = $2`, role, userID)
	return err
}

// --- User Stats ---

func (r *PostgresRepo) GetUserStats(ctx context.Context, userID string) (*model.UserStats, error) {
	s := &model.UserStats{}
	err := r.pool.QueryRow(ctx, `SELECT s.user_id, s.follower_count, s.following_count, (SELECT count(*) FROM tweets t WHERE t.user_id=s.user_id AND t.status='visible' AND `+threadVisible+`) FROM user_stats s WHERE s.user_id = $1`, userID).
		Scan(&s.UserID, &s.FollowerCount, &s.FollowingCount, &s.PostCount)
	if err == pgx.ErrNoRows {
		return &model.UserStats{UserID: userID}, nil
	}
	return s, err
}

// --- Posts ---

func (r *PostgresRepo) CreatePostWithOutbox(ctx context.Context, post *model.Post) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if post.Kind == "" {
		post.Kind = "post"
	}
	var parentOwner, threadOwner string
	if post.ParentID != "" {
		// Lock the referenced posts until commit so deletion cannot race a reply.
		err = tx.QueryRow(ctx, `SELECT user_id, COALESCE(thread_id, id) FROM tweets
            WHERE id=$1 AND status='visible' FOR SHARE`, post.ParentID).Scan(&parentOwner, &post.ThreadID)
		if err == pgx.ErrNoRows {
			return ErrPostUnavailable
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT user_id FROM tweets WHERE id=$1 AND status='visible' FOR SHARE`, post.ThreadID).Scan(&threadOwner)
		if err == pgx.ErrNoRows {
			return ErrPostUnavailable
		}
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO tweets
        (id,user_id,content,status,created_at,kind,question_state,parent_id,thread_id)
        VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''))`,
		post.ID, post.UserID, post.Content, post.Status, post.CreatedAt, post.Kind, post.QuestionState, post.ParentID, post.ThreadID)
	if err != nil {
		return err
	}

	// Replies live in their conversation; top-level posts still fan out to followers.
	if post.ParentID == "" {
		payload, _ := json.Marshal(map[string]string{"tweet_id": post.ID, "user_id": post.UserID, "created_at": post.CreatedAt.Format(time.RFC3339Nano)})
		if _, err = tx.Exec(ctx, `INSERT INTO outbox (event_type,payload) VALUES ('tweet_created',$1)`, payload); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE user_stats SET tweet_count=tweet_count+1 WHERE user_id=$1`, post.UserID); err != nil {
		return err
	}

	// One notification per recipient/post, even if the recipient is also mentioned.
	for _, recipient := range []string{parentOwner, threadOwner} {
		if recipient != "" && recipient != post.UserID {
			if _, err = tx.Exec(ctx, `INSERT INTO notifications (user_id,post_id,kind) VALUES ($1,$2,'reply') ON CONFLICT DO NOTHING`, recipient, post.ID); err != nil {
				return err
			}
		}
	}
	names := MentionUsernames(post.Content)
	if len(names) > 0 {
		_, err = tx.Exec(ctx, `INSERT INTO notifications (user_id,post_id,kind)
            SELECT id,$1,'mention' FROM users WHERE username=ANY($2) AND id<>$3 ON CONFLICT DO NOTHING`, post.ID, names, post.UserID)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepo) GetPostByID(ctx context.Context, id string) (*model.Post, error) {
	p := &model.Post{User: &model.User{}}
	err := r.pool.QueryRow(ctx, `SELECT `+postColumns+` FROM tweets t JOIN users u ON u.id=t.user_id
        WHERE t.id=$1 AND `+threadVisible, id).Scan(postDest(p)...)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return p, err
}

func (r *PostgresRepo) DeletePost(ctx context.Context, id string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var userID string
	err = tx.QueryRow(ctx, `UPDATE tweets SET status = 'deleted' WHERE id = $1 AND status = 'visible' RETURNING user_id`, id).Scan(&userID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `UPDATE user_stats SET tweet_count = GREATEST(tweet_count - 1, 0) WHERE user_id = $1`, userID)
	if err != nil {
		return err
	}

	payload, _ := json.Marshal(map[string]string{"tweet_id": id})
	_, err = tx.Exec(ctx, `INSERT INTO outbox (event_type, payload) VALUES ('tweet_deleted', $1)`, payload)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *PostgresRepo) UpdatePostStatus(ctx context.Context, id string, status string) error {
	_, err := r.pool.Exec(ctx, `UPDATE tweets SET status = $1 WHERE id = $2`, status, id)
	return err
}

func (r *PostgresRepo) GetPostsByUserID(ctx context.Context, userID string, cursor string, limit int) ([]*model.Post, string, error) {
	query := `
		SELECT ` + postColumns + `
		FROM tweets t JOIN users u ON t.user_id = u.id
		WHERE t.user_id = $1 AND t.status = 'visible' AND ` + threadVisible + `
	`
	args := []any{userID}
	if cursor != "" {
		query += ` AND t.id < $3`
		args = append(args, limit+1, cursor)
	} else {
		args = append(args, limit+1)
	}
	query += ` ORDER BY t.id DESC LIMIT $2`
	return r.scanPostsPage(ctx, limit, query, args...)
}

// --- Timeline ---

func (r *PostgresRepo) GetGlobalTimeline(ctx context.Context, cursor string, limit int) ([]*model.Post, string, error) {
	query := `
		SELECT ` + postColumns + `
		FROM tweets t JOIN users u ON t.user_id = u.id
		WHERE t.status = 'visible' AND t.parent_id IS NULL
	`
	args := []any{}
	if cursor != "" {
		query += ` AND t.id < $2`
		args = append(args, limit+1, cursor)
	} else {
		args = append(args, limit+1)
	}
	query += ` ORDER BY t.id DESC LIMIT $1`
	return r.scanPostsPage(ctx, limit, query, args...)
}

func (r *PostgresRepo) GetHomeTimeline(ctx context.Context, userID string, cursor string, limit int) ([]*model.Post, string, error) {
	query := `
		SELECT ` + postColumns + `
		FROM tweets t JOIN users u ON t.user_id = u.id
        WHERE (t.user_id=$1 OR EXISTS (SELECT 1 FROM follows f WHERE f.follower_id=$1 AND f.following_id=t.user_id))
        AND t.status = 'visible' AND t.parent_id IS NULL
	`
	args := []any{userID}
	if cursor != "" {
		query += ` AND t.id < $3`
		args = append(args, limit+1, cursor)
	} else {
		args = append(args, limit+1)
	}
	query += ` ORDER BY t.id DESC LIMIT $2`
	return r.scanPostsPage(ctx, limit, query, args...)
}

func (r *PostgresRepo) InsertTimelineEntries(ctx context.Context, userIDs []string, postID string, createdAt time.Time) error {
	if len(userIDs) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, uid := range userIDs {
		batch.Queue(`INSERT INTO timeline_entries (user_id, tweet_id, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, uid, postID, createdAt)
	}
	br := r.pool.SendBatch(ctx, batch)
	defer br.Close()
	for range userIDs {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func (r *PostgresRepo) DeleteTimelineEntries(ctx context.Context, postID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM timeline_entries WHERE tweet_id = $1`, postID)
	return err
}

// --- Follows ---

func (r *PostgresRepo) Follow(ctx context.Context, followerID, followingID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `INSERT INTO follows (follower_id, following_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, followerID, followingID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Already following — don't inflate counters
		return tx.Commit(ctx)
	}
	_, err = tx.Exec(ctx, `UPDATE user_stats SET following_count = following_count + 1 WHERE user_id = $1`, followerID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE user_stats SET follower_count = follower_count + 1 WHERE user_id = $1`, followingID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepo) Unfollow(ctx context.Context, followerID, followingID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM follows WHERE follower_id = $1 AND following_id = $2`, followerID, followingID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	_, err = tx.Exec(ctx, `UPDATE user_stats SET following_count = GREATEST(following_count - 1, 0) WHERE user_id = $1`, followerID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE user_stats SET follower_count = GREATEST(follower_count - 1, 0) WHERE user_id = $1`, followingID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepo) IsFollowing(ctx context.Context, followerID, followingID string) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM follows WHERE follower_id = $1 AND following_id = $2)`, followerID, followingID).Scan(&exists)
	return exists, err
}

func (r *PostgresRepo) GetFollowers(ctx context.Context, userID string, cursor string, limit int) ([]*model.User, string, error) {
	query := `
		SELECT u.id, u.username, u.display_name, u.avatar_url, u.bio
		FROM follows f JOIN users u ON f.follower_id = u.id
		WHERE f.following_id = $1
	`
	args := []any{userID}
	if cursor != "" {
		query += ` AND u.id < $3`
		args = append(args, limit, cursor)
	} else {
		args = append(args, limit)
	}
	query += ` ORDER BY u.id DESC LIMIT $2`
	return r.scanUsers(ctx, query, args...)
}

func (r *PostgresRepo) GetFollowing(ctx context.Context, userID string, cursor string, limit int) ([]*model.User, string, error) {
	query := `
		SELECT u.id, u.username, u.display_name, u.avatar_url, u.bio
		FROM follows f JOIN users u ON f.following_id = u.id
		WHERE f.follower_id = $1
	`
	args := []any{userID}
	if cursor != "" {
		query += ` AND u.id < $3`
		args = append(args, limit, cursor)
	} else {
		args = append(args, limit)
	}
	query += ` ORDER BY u.id DESC LIMIT $2`
	return r.scanUsers(ctx, query, args...)
}

func (r *PostgresRepo) GetFollowerIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT follower_id FROM follows WHERE following_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// --- Search ---

func (r *PostgresRepo) SearchPosts(ctx context.Context, query string, cursor string, limit int) ([]*model.Post, string, error) {
	sql := `
		SELECT ` + postColumns + `
		FROM tweets t JOIN users u ON t.user_id = u.id
		WHERE t.status = 'visible' AND ` + threadVisible + ` AND t.search_vec @@ plainto_tsquery('english', $1)
	`
	args := []any{query}
	if cursor != "" {
		sql += ` AND t.id < $3`
		args = append(args, limit+1, cursor)
	} else {
		args = append(args, limit+1)
	}
	sql += ` ORDER BY t.id DESC LIMIT $2`
	return r.scanPostsPage(ctx, limit, sql, args...)
}

// --- Outbox ---

func (r *PostgresRepo) ClaimOutboxEvents(ctx context.Context, batchSize int) ([]*model.OutboxEvent, error) {
	rows, err := r.pool.Query(ctx, `
		UPDATE outbox SET status = 'processing', attempts = attempts + 1
		WHERE id IN (
			SELECT id FROM outbox WHERE status = 'pending' ORDER BY created_at LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, event_type, payload, status, attempts, created_at
	`, batchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []*model.OutboxEvent
	for rows.Next() {
		e := &model.OutboxEvent{}
		if err := rows.Scan(&e.ID, &e.EventType, &e.Payload, &e.Status, &e.Attempts, &e.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (r *PostgresRepo) CompleteOutboxEvent(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE outbox SET status = 'done', processed_at = NOW() WHERE id = $1`, id)
	return err
}

func (r *PostgresRepo) FailOutboxEvent(ctx context.Context, id int64) error {
	// Move to dead-letter after 5 attempts to prevent infinite retries
	_, err := r.pool.Exec(ctx, `
		UPDATE outbox SET status = CASE WHEN attempts >= 5 THEN 'dead' ELSE 'pending' END
		WHERE id = $1
	`, id)
	return err
}

// --- Auth tokens ---

func (r *PostgresRepo) CreateRefreshToken(ctx context.Context, token *model.RefreshToken) error {
	_, _ = r.pool.Exec(ctx, `DELETE FROM refresh_tokens WHERE user_id = $1 AND expires_at < NOW()`, token.UserID)
	_, err := r.pool.Exec(ctx, `INSERT INTO refresh_tokens (id, user_id, expires_at) VALUES ($1, $2, $3)`, token.ID, token.UserID, token.ExpiresAt)
	return err
}

func (r *PostgresRepo) GetRefreshToken(ctx context.Context, tokenID string) (*model.RefreshToken, error) {
	t := &model.RefreshToken{}
	err := r.pool.QueryRow(ctx, `SELECT id, user_id, expires_at, created_at FROM refresh_tokens WHERE id = $1`, tokenID).
		Scan(&t.ID, &t.UserID, &t.ExpiresAt, &t.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// ConsumeRefreshToken atomically deletes and returns a single refresh token so concurrent
// replay requests cannot mint multiple token pairs from the same refresh token.
func (r *PostgresRepo) ConsumeRefreshToken(ctx context.Context, tokenID string) (*model.RefreshToken, error) {
	t := &model.RefreshToken{}
	err := r.pool.QueryRow(ctx, `
		DELETE FROM refresh_tokens WHERE id = $1
		RETURNING id, user_id, expires_at, created_at
	`, tokenID).Scan(&t.ID, &t.UserID, &t.ExpiresAt, &t.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return t, err
}

func (r *PostgresRepo) DeleteRefreshToken(ctx context.Context, tokenID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM refresh_tokens WHERE id = $1`, tokenID)
	return err
}

func (r *PostgresRepo) DeleteRefreshTokensByUser(ctx context.Context, userID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM refresh_tokens WHERE user_id = $1`, userID)
	return err
}

// --- API tokens ---

func (r *PostgresRepo) CreateAPIToken(ctx context.Context, token *model.APIToken) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO api_tokens (id, user_id, name, token_hash, prefix, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, token.ID, token.UserID, token.Name, token.TokenHash, token.Prefix, token.CreatedAt)
	return err
}

func (r *PostgresRepo) ListAPITokensByUser(ctx context.Context, userID string) ([]*model.APIToken, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, user_id, name, prefix, last_used, created_at
		FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []*model.APIToken
	for rows.Next() {
		t := &model.APIToken{}
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.LastUsed, &t.CreatedAt); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

func (r *PostgresRepo) DeleteAPIToken(ctx context.Context, id string, userID string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM api_tokens WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (r *PostgresRepo) GetAPITokenByHash(ctx context.Context, hash string) (*model.APIToken, error) {
	t := &model.APIToken{}
	err := r.pool.QueryRow(ctx, `
		SELECT id, user_id, name, token_hash, prefix, last_used, created_at
		FROM api_tokens WHERE token_hash = $1
	`, hash).Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.Prefix, &t.LastUsed, &t.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return t, err
}

func (r *PostgresRepo) TouchAPIToken(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `UPDATE api_tokens SET last_used = NOW() WHERE id = $1`, id)
	return err
}

// --- Agent actions ---

func (r *PostgresRepo) CreateAgentAction(ctx context.Context, action *model.AgentAction) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO agent_actions (id, agent_id, action_type, target_type, target_id, reasoning, reversible)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, action.ID, action.AgentID, action.ActionType, action.TargetType, action.TargetID, action.Reasoning, action.Reversible)
	return err
}

func (r *PostgresRepo) GetAgentActions(ctx context.Context, since time.Time, limit int) ([]*model.AgentAction, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, agent_id, action_type, target_type, target_id, reasoning, reversible, reversed, created_at
		FROM agent_actions WHERE created_at >= $1 ORDER BY created_at DESC LIMIT $2
	`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var actions []*model.AgentAction
	for rows.Next() {
		a := &model.AgentAction{}
		if err := rows.Scan(&a.ID, &a.AgentID, &a.ActionType, &a.TargetType, &a.TargetID, &a.Reasoning, &a.Reversible, &a.Reversed, &a.CreatedAt); err != nil {
			return nil, err
		}
		actions = append(actions, a)
	}
	return actions, rows.Err()
}

// --- Helpers ---

func (r *PostgresRepo) scanPostsPage(ctx context.Context, limit int, query string, args ...any) ([]*model.Post, string, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var posts []*model.Post
	for rows.Next() {
		t := &model.Post{User: &model.User{}}
		if err := rows.Scan(postDest(t)...); err != nil {
			return nil, "", err
		}
		posts = append(posts, t)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("scanning posts: %w", err)
	}
	var nextCursor string
	if limit > 0 && len(posts) > limit {
		posts = posts[:limit]
		nextCursor = posts[limit-1].ID
	}
	return posts, nextCursor, nil
}

func (r *PostgresRepo) scanUsers(ctx context.Context, query string, args ...any) ([]*model.User, string, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var users []*model.User
	var nextCursor string
	for rows.Next() {
		u := &model.User{}
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarURL, &u.Bio); err != nil {
			return nil, "", err
		}
		users = append(users, u)
		nextCursor = u.ID
	}
	return users, nextCursor, rows.Err()
}

// escapeLike escapes ILIKE special characters to prevent wildcard injection
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
