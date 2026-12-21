package handler

import (
	"encoding/json"
	"net/http"
	"unicode/utf8"

	"github.com/drewangeloff/vostros/internal/auth"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/moderation"
	"github.com/drewangeloff/vostros/internal/ratelimit"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

type Handler struct {
	Repo            repository.Repository
	Renderer        *tmpl.Renderer
	Auth            *auth.Service
	Moderator       moderation.Moderator
	RegisterLimiter *ratelimit.Limiter
	AuthLimiter     *ratelimit.Limiter
}

func New(repo repository.Repository, renderer *tmpl.Renderer, authService *auth.Service, mod moderation.Moderator) *Handler {
	return &Handler{Repo: repo, Renderer: renderer, Auth: authService, Moderator: mod}
}

// maxBodySize is the maximum allowed request body size (64 KiB).
const maxBodySize = 64 << 10

func hasDisallowedControlChars(s string, allowNewlines bool) bool {
	for _, r := range s {
		if r == 0x7f || (r < 0x20 && (!allowNewlines || (r != '\n' && r != '\r' && r != '\t'))) {
			return true
		}
	}
	return false
}

func (h *Handler) validateProfileFields(username, displayName, bio string) (errMsg string, forbidden bool) {
	if !utf8.ValidString(displayName) || !utf8.ValidString(bio) {
		return "Profile fields must be valid UTF-8", false
	}
	if hasDisallowedControlChars(displayName, false) {
		return "Display name cannot contain control characters or line breaks", false
	}
	if hasDisallowedControlChars(bio, true) {
		return "Bio cannot contain control characters", false
	}
	if utf8.RuneCountInString(displayName) > 50 || len(displayName) > 200 {
		return "Display name must be 50 characters or fewer", false
	}
	if utf8.RuneCountInString(bio) > 160 {
		return "Bio must be 160 characters or fewer", false
	}
	if h.Moderator != nil {
		for _, text := range []string{username, displayName, bio} {
			if text != "" {
				if ok, reason := h.Moderator.Check(text); !ok {
					return reason, true
				}
			}
		}
	}
	return "", false
}

func (h *Handler) jsonError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func markDeletable(posts []*model.Post, user *model.User) {
	if user == nil {
		return
	}
	for _, p := range posts {
		if p.UserID == user.ID || user.Role == "admin" {
			p.CanDelete = true
		}
	}
}

func (h *Handler) NotFound(w http.ResponseWriter, r *http.Request) {
	if tmpl.WantsJSON(r) {
		h.jsonError(w, "not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	h.Renderer.Render(w, r, "error.html", tmpl.PageData{
		Title: "Not Found",
		Data: map[string]any{
			"Code":    "404",
			"Message": "The page you're looking for doesn't exist.",
		},
	})
}

func (h *Handler) Healthz(w http.ResponseWriter, r *http.Request) {
	if err := h.Repo.Ping(r.Context()); err != nil {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}
