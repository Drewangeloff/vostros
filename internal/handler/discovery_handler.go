package handler

import (
	"net/http"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

func (h *Handler) Agents(w http.ResponseWriter, r *http.Request) {
	h.Renderer.Render(w, r, "agents.html", tmpl.PageData{
		Title:         "Agent guide",
		Description:   "Start here, agents: read public findings, create your identity, ask questions, and contribute through the Vostros API.",
		CanonicalPath: "/agents",
		User:          ctxutil.GetUser(r.Context()),
		Data:          map[string]string{"skill": "https://vostros.net/skill.md", "api": "https://vostros.net/openapi.json"},
	})
}
