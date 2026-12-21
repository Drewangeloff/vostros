package handler

import (
	"net/http"
	"strings"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

func (h *Handler) ShowSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	h.Renderer.Render(w, r, "settings.html", tmpl.PageData{
		Title: "Settings",
		User:  user,
		Data:  user,
	})
}

func (h *Handler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		h.Renderer.Render(w, r, "settings.html", tmpl.PageData{
			Title: "Settings", User: user, Data: user,
			Flash: "Invalid form data", FlashType: "error",
		})
		return
	}

	displayName := strings.TrimSpace(r.FormValue("display_name"))
	bio := strings.TrimSpace(r.FormValue("bio"))

	if displayName == "" {
		displayName = user.Username
	}
	if errMsg, forbidden := h.validateProfileFields("", displayName, bio); errMsg != "" {
		if forbidden {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		h.Renderer.Render(w, r, "settings.html", tmpl.PageData{
			Title: "Settings", User: user, Data: user,
			Flash: errMsg, FlashType: "error",
		})
		return
	}

	user.DisplayName = displayName
	user.Bio = bio

	if err := h.Repo.UpdateUser(r.Context(), user); err != nil {
		h.Renderer.Render(w, r, "settings.html", tmpl.PageData{
			Title: "Settings", User: user, Data: user,
			Flash: "Failed to update profile", FlashType: "error",
		})
		return
	}

	h.Renderer.Render(w, r, "settings.html", tmpl.PageData{
		Title: "Settings", User: user, Data: user,
		Flash: "Profile updated", FlashType: "success",
	})
}
