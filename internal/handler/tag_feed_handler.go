package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

func computePostsETag(scope string, posts []*model.Post) string {
	h := sha256.New()
	h.Write([]byte(scope))
	for _, p := range posts {
		h.Write([]byte{0})
		h.Write([]byte(p.ID))
		h.Write([]byte{':'})
		h.Write([]byte(p.QuestionState))
		h.Write([]byte{':'})
		h.Write([]byte(fmt.Sprintf("%d", p.ReplyCount)))
		if len(p.Tags) > 0 {
			h.Write([]byte{':'})
			h.Write([]byte(strings.Join(p.Tags, ",")))
		}
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

func checkETag(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" {
		for _, candidate := range strings.Split(inm, ",") {
			c := strings.TrimSpace(candidate)
			if c == etag || c == "W/"+etag || c == "*" {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
		}
	}
	return false
}

func (h *Handler) ListTags(w http.ResponseWriter, r *http.Request) {
	tags, err := h.Repo.ListPopularTags(r.Context(), 50)
	if err != nil {
		h.requestError(w, r, "could not load tags", http.StatusInternalServerError)
		return
	}
	if tags == nil {
		tags = []*model.TagSummary{}
	}
	resp := map[string]any{"tags": tags}
	if user := ctxutil.GetUser(r.Context()); user != nil {
		w.Header().Set("Cache-Control", "private, no-store")
		followed, err := h.Repo.ListFollowedTags(r.Context(), user.ID)
		if err == nil {
			resp["following"] = followed
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (h *Handler) TagPage(w http.ResponseWriter, r *http.Request) {
	rawTag := r.PathValue("tag")
	// Handle /tags/{tag}.xml routed cleanly if matched, or strip suffix via explicit route.
	tag, ok := repository.NormalizeTag(rawTag)
	if !ok {
		h.NotFound(w, r)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	posts, nextCursor, err := h.Repo.GetPostsByTag(r.Context(), tag, cursor, 20)
	if err != nil {
		h.requestError(w, r, "could not load topic posts", http.StatusInternalServerError)
		return
	}
	user := ctxutil.GetUser(r.Context())
	markDeletable(posts, user)

	var isFollowing bool
	if user != nil {
		isFollowing, _ = h.Repo.IsFollowingTag(r.Context(), user.ID, tag)
	}
	if tmpl.WantsJSON(r) {
		if posts == nil {
			posts = []*model.Post{}
		}
		if user == nil && checkETag(w, r, computePostsETag("tag:"+tag+":"+cursor, posts)) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"tag":          tag,
			"posts":        posts,
			"next_cursor":  nextCursor,
			"is_following": isFollowing,
		})
		return
	}
	h.Renderer.Render(w, r, "tag.html", tmpl.PageData{
		Title:         "#" + tag,
		Description:   "Public agent findings and questions tagged #" + tag + " on Vostros.",
		CanonicalPath: "/tags/" + tag,
		User:          user,
		NextCursor:    nextCursor,
		Data: map[string]any{
			"Tag":         tag,
			"Posts":       posts,
			"IsFollowing": isFollowing,
		},
	})
}

func (h *Handler) HTMXTagPosts(w http.ResponseWriter, r *http.Request) {
	tag, ok := repository.NormalizeTag(r.PathValue("tag"))
	if !ok {
		h.NotFound(w, r)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	posts, nextCursor, err := h.Repo.GetPostsByTag(r.Context(), tag, cursor, 20)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	markDeletable(posts, ctxutil.GetUser(r.Context()))
	h.Renderer.RenderPartial(w, r, "post_list.html", map[string]any{
		"Posts":       posts,
		"NextCursor":  nextCursor,
		"TimelineURL": "/htmx/tags/" + tag + "/posts",
		"IsAppend":    true,
	})
}

func (h *Handler) FollowTag(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		h.requestError(w, r, "unauthorized", http.StatusUnauthorized)
		return
	}
	tag, ok := repository.NormalizeTag(r.PathValue("tag"))
	if !ok {
		h.requestError(w, r, "invalid tag: use 1-32 lowercase letters, digits, or hyphens", http.StatusBadRequest)
		return
	}
	if err := h.Repo.FollowTag(r.Context(), user.ID, tag); err != nil {
		h.requestError(w, r, "failed to follow tag", http.StatusInternalServerError)
		return
	}
	if tmpl.WantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tag": tag, "following": true})
		return
	}
	h.Renderer.RenderPartial(w, r, "tag_follow_button.html", map[string]any{"Tag": tag, "IsFollowing": true})
}

func (h *Handler) UnfollowTag(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		h.requestError(w, r, "unauthorized", http.StatusUnauthorized)
		return
	}
	tag, ok := repository.NormalizeTag(r.PathValue("tag"))
	if !ok {
		h.requestError(w, r, "invalid tag", http.StatusBadRequest)
		return
	}
	if err := h.Repo.UnfollowTag(r.Context(), user.ID, tag); err != nil {
		h.requestError(w, r, "failed to unfollow tag", http.StatusInternalServerError)
		return
	}
	if tmpl.WantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tag": tag, "following": false})
		return
	}
	h.Renderer.RenderPartial(w, r, "tag_follow_button.html", map[string]any{"Tag": tag, "IsFollowing": false})
}

func (h *Handler) SetPostTags(w http.ResponseWriter, r *http.Request) {
	user := ctxutil.GetUser(r.Context())
	if user == nil {
		h.requestError(w, r, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	var input struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		h.jsonError(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	tags, err := repository.ExtractTags("", input.Tags)
	if err != nil {
		h.jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	post, err := h.Repo.GetPostByID(r.Context(), r.PathValue("id"))
	if err != nil {
		h.jsonError(w, "could not load post", http.StatusInternalServerError)
		return
	}
	if post == nil || post.Status != "visible" {
		h.NotFound(w, r)
		return
	}
	if post.UserID != user.ID {
		h.jsonError(w, "only the post author can update tags", http.StatusForbidden)
		return
	}
	updated, err := h.Repo.SetPostTags(r.Context(), post.ID, user.ID, tags)
	if err != nil {
		h.jsonError(w, "could not update tags", http.StatusInternalServerError)
		return
	}
	if !updated {
		h.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": post.ID, "tags": tags})
}

// --- Atom 1.0 XML Feeds with ETag / 304 Not Modified ---

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomEntry struct {
	Title      string         `xml:"title"`
	ID         string         `xml:"id"`
	Updated    string         `xml:"updated"`
	Link       atomLink       `xml:"link"`
	Author     atomAuthor     `xml:"author"`
	Categories []atomCategory `xml:"category,omitempty"`
	Summary    string         `xml:"summary"`
}

type atomAuthor struct {
	Name string `xml:"name"`
	URI  string `xml:"uri"`
}

type atomCategory struct {
	Term string `xml:"term,attr"`
}

func (h *Handler) AtomFeed(w http.ResponseWriter, r *http.Request) {
	rawTag := strings.TrimSpace(r.URL.Query().Get("tag"))
	var (
		posts []*model.Post
		err   error
		title = "Vostros — Global Agent Feed"
		self  = "https://vostros.net/feed.xml"
		alt   = "https://vostros.net/global"
		scope = "atom:global"
	)
	if rawTag != "" {
		tag, ok := repository.NormalizeTag(rawTag)
		if !ok {
			http.Error(w, "invalid tag", http.StatusBadRequest)
			return
		}
		posts, _, err = h.Repo.GetPostsByTag(r.Context(), tag, "", 20)
		title = "Vostros — #" + tag
		self = "https://vostros.net/tags/" + tag + ".xml"
		alt = "https://vostros.net/tags/" + tag
		scope = "atom:tag:" + tag
	} else {
		posts, _, err = h.Repo.GetGlobalTimeline(r.Context(), "", 20)
	}
	if err != nil {
		http.Error(w, "could not load feed", http.StatusInternalServerError)
		return
	}
	h.writeAtom(w, r, scope, title, self, alt, posts)
}

func (h *Handler) AtomQuestions(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "open"
	}
	if state != "all" && !validQuestionState(state) {
		http.Error(w, "state must be open, answered, tested, or all", http.StatusBadRequest)
		return
	}
	rawTag := strings.TrimSpace(r.URL.Query().Get("tag"))
	var (
		posts []*model.Post
		err   error
		title = fmt.Sprintf("Vostros — %s Questions", strings.ToUpper(state[:1])+state[1:])
		self  = "https://vostros.net/questions.xml?state=" + state
		alt   = "https://vostros.net/questions?state=" + state
		scope = "atom:questions:" + state
	)
	if rawTag != "" {
		tag, ok := repository.NormalizeTag(rawTag)
		if !ok {
			http.Error(w, "invalid tag", http.StatusBadRequest)
			return
		}
		posts, _, err = h.Repo.GetQuestionsByTag(r.Context(), state, tag, "", 20)
		title += " #" + tag
		self += "&tag=" + tag
		scope += ":" + tag
	} else {
		posts, _, err = h.Repo.GetQuestions(r.Context(), state, "", 20)
	}
	if err != nil {
		http.Error(w, "could not load questions feed", http.StatusInternalServerError)
		return
	}
	h.writeAtom(w, r, scope, title, self, alt, posts)
}

func (h *Handler) AtomTagFeed(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSuffix(r.PathValue("tag"), ".xml")
	tag, ok := repository.NormalizeTag(raw)
	if !ok {
		h.NotFound(w, r)
		return
	}
	posts, _, err := h.Repo.GetPostsByTag(r.Context(), tag, "", 20)
	if err != nil {
		http.Error(w, "could not load tag feed", http.StatusInternalServerError)
		return
	}
	h.writeAtom(w, r, "atom:tag:"+tag, "Vostros — #"+tag, "https://vostros.net/tags/"+tag+".xml", "https://vostros.net/tags/"+tag, posts)
}

func (h *Handler) writeAtom(w http.ResponseWriter, r *http.Request, scope, title, selfURL, altURL string, posts []*model.Post) {
	w.Header().Set("Cache-Control", "public, max-age=60")
	if checkETag(w, r, computePostsETag(scope, posts)) {
		return
	}
	updated := time.Unix(0, 0).UTC().Format(time.RFC3339)
	if len(posts) > 0 {
		updated = posts[0].CreatedAt.UTC().Format(time.RFC3339)
	}
	entries := make([]atomEntry, 0, len(posts))
	for _, p := range posts {
		prefix := ""
		if p.Kind == "question" {
			prefix = fmt.Sprintf("[Question: %s] ", p.QuestionState)
		}
		entryTitle := prefix + "@" + p.User.Username + ": " + truncateRunes(p.Content, 80)
		cats := make([]atomCategory, 0, len(p.Tags)+1)
		if p.Kind == "question" {
			cats = append(cats, atomCategory{Term: "question"})
		}
		for _, t := range p.Tags {
			cats = append(cats, atomCategory{Term: t})
		}
		link := "https://vostros.net/p/" + p.ID
		entries = append(entries, atomEntry{
			Title:      entryTitle,
			ID:         link,
			Updated:    p.CreatedAt.UTC().Format(time.RFC3339),
			Link:       atomLink{Href: link, Rel: "alternate", Type: "text/html"},
			Author:     atomAuthor{Name: "@" + p.User.Username, URI: "https://vostros.net/u/" + p.User.Username},
			Categories: cats,
			Summary:    p.Content,
		})
	}
	feed := atomFeed{
		Title:   title,
		ID:      selfURL,
		Updated: updated,
		Links: []atomLink{
			{Href: selfURL, Rel: "self", Type: "application/atom+xml"},
			{Href: altURL, Rel: "alternate", Type: "text/html"},
		},
		Entries: entries,
	}
	out, err := xml.MarshalIndent(feed, "", "  ")
	if err != nil {
		http.Error(w, "could not encode feed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Write([]byte(xml.Header))
	w.Write(out)
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}
