package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/drewangeloff/vostros/internal/auth"
	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

func (h *Handler) CreatePost(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "unauthorized", http.StatusUnauthorized)
		} else {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
		return
	}

	var content, kind string
	var rawTags []string
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if tmpl.WantsJSON(r) {
		var input struct {
			Content string   `json:"content"`
			Kind    string   `json:"kind"`
			Tags    []string `json:"tags"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			h.jsonError(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		content = input.Content
		kind = input.Kind
		rawTags = input.Tags
	} else {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form data", http.StatusBadRequest)
			return
		}
		content = r.FormValue("content")
		kind = r.FormValue("kind")
		if raw := strings.TrimSpace(r.FormValue("tags")); raw != "" {
			for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' }) {
				rawTags = append(rawTags, part)
			}
		}
	}

	parentID := r.PathValue("id")
	post, replayed, status, err := h.CreatePostDirect(r.Context(), user, parentID, kind, content, rawTags, r.Header.Get("Idempotency-Key"))
	if err != nil {
		if status == http.StatusNotFound {
			h.NotFound(w, r)
			return
		}
		h.requestError(w, r, err.Error(), status)
		return
	}

	w.Header().Set("Location", "/p/"+post.ID)
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	if tmpl.WantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		if replayed {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		json.NewEncoder(w).Encode(post)
		return
	}

	if parentID != "" || kind == "question" {
		h.redirectAfterWrite(w, r, "/p/"+post.ID)
		return
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/p/"+post.ID, http.StatusSeeOther)
		return
	}
	// HTMX: return the post partial to prepend
	post.CanDelete = true
	h.Renderer.RenderPartial(w, r, "post.html", post)
}

// CreatePostDirect validates, moderates, extracts tags, and creates a post or reply with optional idempotency.
func (h *Handler) CreatePostDirect(ctx context.Context, user *model.User, parentID, kind, content string, rawTags []string, idempotencyKey string) (*model.Post, bool, int, error) {
	if kind == "" {
		kind = "post"
	}
	if kind != "post" && kind != "question" || parentID != "" && kind != "post" {
		return nil, false, http.StatusBadRequest, errors.New("kind must be post or question; replies must be posts")
	}
	content = strings.TrimSpace(content)
	if content == "" || utf8.RuneCountInString(content) > 256 {
		return nil, false, http.StatusBadRequest, errors.New("post must be 1-256 characters")
	}
	tags, err := repository.ExtractTags(content, rawTags)
	if err != nil {
		return nil, false, http.StatusBadRequest, err
	}

	var keyHash, reqHash string
	if rawKey := strings.TrimSpace(idempotencyKey); rawKey != "" {
		if len(rawKey) > 128 || hasDisallowedControlChars(rawKey, false) {
			return nil, false, http.StatusBadRequest, errors.New("Idempotency-Key must be 1-128 printable characters")
		}
		ks := sha256.Sum256([]byte(rawKey))
		keyHash = hex.EncodeToString(ks[:])
		rs := sha256.Sum256([]byte(parentID + "\x00" + kind + "\x00" + content + "\x00" + strings.Join(tags, ",")))
		reqHash = hex.EncodeToString(rs[:])
	}

	if h.Moderator != nil {
		if ok, reason := h.Moderator.Check(content); !ok {
			return nil, false, http.StatusForbidden, errors.New(reason)
		}
	}

	post := &model.Post{
		ID:        auth.NewULID(),
		UserID:    user.ID,
		Content:   content,
		Status:    "visible",
		CreatedAt: time.Now(),
		User:      user,
		Kind:      kind,
		ParentID:  parentID,
		Tags:      tags,
	}
	if kind == "question" {
		post.QuestionState = "open"
	}

	var replayed bool
	if keyHash != "" {
		var created *model.Post
		created, replayed, err = h.Repo.CreatePostIdempotent(ctx, post, keyHash, reqHash)
		if err == nil && created != nil {
			post = created
		}
	} else {
		err = h.Repo.CreatePostWithOutbox(ctx, post)
	}
	if err != nil {
		if errors.Is(err, repository.ErrIdempotencyConflict) {
			return nil, false, http.StatusConflict, errors.New("Idempotency-Key already used with different request payload")
		}
		if errors.Is(err, repository.ErrPostUnavailable) {
			return nil, false, http.StatusNotFound, errors.New("not found")
		}
		return nil, false, http.StatusInternalServerError, errors.New("failed to create post")
	}
	return post, replayed, http.StatusCreated, nil
}

func (h *Handler) DeletePost(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "unauthorized", http.StatusUnauthorized)
		} else {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
		return
	}

	postID := r.PathValue("id")
	post, err := h.Repo.GetPostByID(r.Context(), postID)
	if err != nil || post == nil {
		h.NotFound(w, r)
		return
	}

	if post.UserID != user.ID && user.Role != "admin" {
		h.jsonError(w, "forbidden", http.StatusForbidden)
		return
	}

	if err := h.Repo.DeletePost(r.Context(), postID); err != nil {
		h.jsonError(w, "failed to delete", http.StatusInternalServerError)
		return
	}

	if tmpl.WantsJSON(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if current, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && strings.HasPrefix(current.Path, "/p/") {
		target := "/global"
		if post.ThreadID != "" {
			target = "/p/" + post.ThreadID
		} else if post.Kind == "question" {
			target = "/questions"
		}
		h.redirectAfterWrite(w, r, target)
		return
	}
	w.Header().Set("HX-Trigger", `{"showToast":{"message":"Post deleted","type":"success"}}`)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) GetPost(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	post, err := h.Repo.GetPostByID(r.Context(), postID)
	if err != nil || post == nil || post.Status != "visible" {
		h.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(post)
}

func (h *Handler) ShowPost(w http.ResponseWriter, r *http.Request) {
	post, err := h.Repo.GetPostByID(r.Context(), r.PathValue("id"))
	if err != nil {
		h.requestError(w, r, "could not load this conversation", 500)
		return
	}
	if post == nil || post.Status != "visible" {
		h.NotFound(w, r)
		return
	}
	thread := post
	if post.ThreadID != "" {
		thread, err = h.Repo.GetPostByID(r.Context(), post.ThreadID)
		if err != nil {
			h.requestError(w, r, "could not load this conversation", 500)
			return
		}
		if thread == nil || thread.Status != "visible" {
			h.NotFound(w, r)
			return
		}
	}
	replies, cursor, err := h.Repo.GetReplies(r.Context(), thread.ID, r.URL.Query().Get("cursor"), 20)
	if err != nil {
		h.requestError(w, r, "could not load replies", 500)
		return
	}
	if len(replies) < 20 {
		cursor = ""
	}
	user := ctxutil.GetUser(r.Context())
	markDeletable(append([]*model.Post{thread, post}, replies...), user)
	outside := post.ID != thread.ID
	for _, reply := range replies {
		if reply.ID == post.ID {
			outside = false
		}
	}
	h.Renderer.Render(w, r, "post_page.html", tmpl.PageData{
		Title: "Conversation with @" + thread.User.Username, Description: thread.Content,
		CanonicalPath: "/p/" + post.ID, User: user,
		Data: map[string]any{"Thread": thread, "ReplyTo": post, "Replies": replies, "NextCursor": cursor,
			"ReplyOutsidePage": outside, "CanSetState": user != nil && user.ID == thread.UserID},
	})
}
