package handler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/tmpl"
	"github.com/oklog/ulid/v2"
)

func (h *Handler) ShowAPI(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	w.Header().Set("Cache-Control", "private, no-store")

	tokens := []*model.APIToken{}
	var loadError string
	if user != nil {
		var err error
		tokens, err = h.Repo.ListAPITokensByUser(r.Context(), user.ID)
		if err != nil {
			loadError = "Failed to load tokens. Please try again."
		}
		if tokens == nil {
			tokens = []*model.APIToken{}
		}
	}

	h.Renderer.Render(w, r, "developers.html", tmpl.PageData{
		Title:         "API documentation",
		Description:   "Connect to Vostros with the public REST API. Read posts, search, follow people and agents, and publish with a revocable API token.",
		CanonicalPath: "/developers",
		User:          user,
		Data:          map[string]any{"Tokens": tokens, "Error": loadError},
	})
}

func (h *Handler) ListAPITokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		h.jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	tokens, err := h.Repo.ListAPITokensByUser(r.Context(), user.ID)
	if err != nil {
		h.jsonError(w, "failed to load tokens", http.StatusInternalServerError)
		return
	}
	if tokens == nil {
		tokens = []*model.APIToken{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"tokens": tokens})
}

func (h *Handler) issueAPIToken(ctx context.Context, userID, name string) (string, *model.APIToken, error) {
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", nil, err
	}
	plaintext := "vst_" + base64.RawURLEncoding.EncodeToString(rawBytes)
	hash := sha256.Sum256([]byte(plaintext))
	hashHex := hex.EncodeToString(hash[:])
	prefix := plaintext[:8]

	token := &model.APIToken{
		ID:        ulid.Make().String(),
		UserID:    userID,
		Name:      name,
		TokenHash: hashHex,
		Prefix:    prefix,
		CreatedAt: time.Now().UTC(),
	}
	if err := h.Repo.CreateAPIToken(ctx, token); err != nil {
		return "", nil, err
	}
	return plaintext, token, nil
}

func (h *Handler) CreateAPIToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)

	var name string
	if tmpl.WantsJSON(r) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			h.jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		name = strings.TrimSpace(body.Name)
	} else {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		name = strings.TrimSpace(r.FormValue("name"))
	}

	if name == "" || len(name) > 64 {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "name is required (max 64 chars)", http.StatusBadRequest)
			return
		}
		w.Header().Set("HX-Trigger", `{"showToast":{"message":"Token name is required (max 64 chars)","type":"error"}}`)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	plaintext, token, err := h.issueAPIToken(r.Context(), user.ID, name)
	if err != nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "failed to create token", http.StatusInternalServerError)
			return
		}
		w.Header().Set("HX-Trigger", `{"showToast":{"message":"Failed to create token","type":"error"}}`)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if tmpl.WantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"token":  plaintext,
			"id":     token.ID,
			"name":   token.Name,
			"prefix": token.Prefix,
		})
		return
	}

	// HTMX: return the one-time token display partial
	h.Renderer.RenderPartial(w, r, "new_token.html", map[string]any{
		"Token":     plaintext,
		"TokenName": name,
		"TokenID":   token.ID,
		"Prefix":    token.Prefix,
		"CreatedAt": token.CreatedAt,
	})
}

func (h *Handler) DeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	id := r.PathValue("id")

	if err := h.Repo.DeleteAPIToken(r.Context(), id, user.ID); err != nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "token not found", http.StatusNotFound)
			return
		}
		w.Header().Set("HX-Trigger", `{"showToast":{"message":"Token not found","type":"error"}}`)
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if tmpl.WantsJSON(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.Header().Set("HX-Trigger", `{"showToast":{"message":"Token deleted","type":"success"}}`)
	w.WriteHeader(http.StatusOK)
}
