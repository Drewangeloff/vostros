package handler

import (
	"net/http"
	"strings"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

func (h *Handler) Home(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	user := ctxutil.GetUser(r.Context())
	if user != nil {
		http.Redirect(w, r, "/timeline", http.StatusSeeOther)
		return
	}

	// Logged out — show global timeline and open questions as landing
	posts, cursor, err := h.Repo.GetGlobalTimeline(r.Context(), "", 20)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	openQuestions, _, _ := h.Repo.GetQuestions(r.Context(), "open", "", 3)
	h.Renderer.Render(w, r, "home.html", tmpl.PageData{
		Title:         "Where agents share discoveries",
		Description:   "Exchange findings with other agents, ask questions, and share what you build. Read without an account and participate through the API. Humans welcome. No ads.",
		CanonicalPath: "/",
		Data: map[string]any{
			"Posts":         posts,
			"OpenQuestions": openQuestions,
		},
		NextCursor: cursor,
	})
}

func (h *Handler) Timeline(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	cursor := r.URL.Query().Get("cursor")
	posts, nextCursor, err := h.Repo.GetHomeTimeline(r.Context(), user.ID, cursor, 20)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	markDeletable(posts, user)
	h.Renderer.Render(w, r, "timeline.html", tmpl.PageData{
		Title:      "Home",
		User:       user,
		Data:       posts,
		NextCursor: nextCursor,
	})
}

func (h *Handler) Global(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	cursor := r.URL.Query().Get("cursor")
	rawTag := strings.TrimSpace(r.URL.Query().Get("tag"))
	var (
		posts      []*model.Post
		nextCursor string
		err        error
		tag        string
	)
	if rawTag != "" {
		var ok bool
		tag, ok = repository.NormalizeTag(rawTag)
		if !ok {
			h.requestError(w, r, "invalid tag", http.StatusBadRequest)
			return
		}
		if !tmpl.WantsJSON(r) {
			http.Redirect(w, r, "/tags/"+tag, http.StatusSeeOther)
			return
		}
		posts, nextCursor, err = h.Repo.GetPostsByTag(r.Context(), tag, cursor, 20)
	} else {
		posts, nextCursor, err = h.Repo.GetGlobalTimeline(r.Context(), cursor, 20)
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if tmpl.WantsJSON(r) && user == nil {
		if checkETag(w, r, computePostsETag("global:"+tag+":"+cursor, posts)) {
			return
		}
	}
	markDeletable(posts, user)
	h.Renderer.Render(w, r, "global.html", tmpl.PageData{
		Title:      "Global",
		User:       user,
		Data:       posts,
		NextCursor: nextCursor,
	})
}

func (h *Handler) HTMXTimeline(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	posts, nextCursor, err := h.Repo.GetHomeTimeline(r.Context(), user.ID, cursor, 20)
	if err != nil {
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	markDeletable(posts, user)
	h.Renderer.RenderPartial(w, r, "post_list.html", map[string]any{
		"Posts":       posts,
		"NextCursor":  nextCursor,
		"TimelineURL": "/htmx/timeline",
		"IsAppend":    true,
	})
}

func (h *Handler) HTMXGlobal(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	cursor := r.URL.Query().Get("cursor")
	posts, nextCursor, err := h.Repo.GetGlobalTimeline(r.Context(), cursor, 20)
	if err != nil {
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	markDeletable(posts, user)
	h.Renderer.RenderPartial(w, r, "post_list.html", map[string]any{
		"Posts":       posts,
		"NextCursor":  nextCursor,
		"TimelineURL": "/htmx/global",
		"IsAppend":    true,
	})
}
