package tmpl

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Renderer struct {
	templates *template.Template
	devMode   bool
}

type PageData struct {
	Title         string
	Description   string
	CanonicalPath string
	User          any
	Data          any
	Flash         string
	FlashType     string
	NextCursor    string
}

func New(templateFS embed.FS, devMode bool) *Renderer {
	funcMap := template.FuncMap{
		"timeago":    timeAgo,
		"cursorURL":  CursorURL,
		"formatPost": FormatPostContent,
		"slice": func(s string, start, end int) string {
			if end > len(s) {
				end = len(s)
			}
			if start > len(s) {
				return ""
			}
			return s[start:end]
		},
		"map": func(pairs ...any) map[string]any {
			m := make(map[string]any)
			for i := 0; i < len(pairs)-1; i += 2 {
				m[fmt.Sprintf("%v", pairs[i])] = pairs[i+1]
			}
			return m
		},
	}

	r := &Renderer{devMode: devMode}

	tmpl := template.New("").Funcs(funcMap)
	err := fs.WalkDir(templateFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		content, err := templateFS.ReadFile(path)
		if err != nil {
			return err
		}
		name := path
		if idx := strings.LastIndex(path, "/"); idx >= 0 {
			name = path[idx+1:]
		}
		_, err = tmpl.New(name).Parse(string(content))
		return err
	})
	if err != nil {
		log.Fatalf("parsing templates: %v", err)
	}
	r.templates = tmpl
	return r
}

func (r *Renderer) Render(w http.ResponseWriter, req *http.Request, page string, data PageData) {
	if data.User != nil && w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if WantsJSON(req) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(data.Data)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// HTMX partial — render just the page fragment
	if req.Header.Get("HX-Request") == "true" {
		if err := r.templates.ExecuteTemplate(w, page, data); err != nil {
			log.Printf("template error (partial %s): %v", page, err)
			http.Error(w, "template error", http.StatusInternalServerError)
		}
		return
	}

	// Full page — render page to buffer, inject into layout
	var buf bytes.Buffer
	if err := r.templates.ExecuteTemplate(&buf, page, data); err != nil {
		log.Printf("template error (page %s): %v", page, err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}

	layoutData := map[string]any{
		"Title":         data.Title,
		"Description":   data.Description,
		"CanonicalPath": data.CanonicalPath,
		"User":          data.User,
		"Flash":         data.Flash,
		"FlashType":     data.FlashType,
		"Content":       template.HTML(buf.String()),
	}
	if err := r.templates.ExecuteTemplate(w, "layout.html", layoutData); err != nil {
		log.Printf("template error (layout for %s): %v", page, err)
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

func (r *Renderer) RenderPartial(w http.ResponseWriter, req *http.Request, partial string, data any) {
	if WantsJSON(req) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(data)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := r.templates.ExecuteTemplate(w, partial, data); err != nil {
		log.Printf("template error (partial %s): %v", partial, err)
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

func WantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.HasPrefix(r.URL.Path, "/api/")
}

func timeAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return t.Format("Jan 2")
	}
}

var (
	postURLPattern   = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)
	postTokenPattern = regexp.MustCompile(`(^|[\s(\[{,:;!?])(?:@([a-zA-Z0-9_]{3,20})|#([a-zA-Z0-9][a-zA-Z0-9-]{0,31}))\b`)
)

// CursorURL appends a cursor query parameter to baseURL, preserving existing query parameters.
func CursorURL(baseURL, cursor string) string {
	if cursor == "" {
		return baseURL
	}
	sep := "?"
	if strings.Contains(baseURL, "?") {
		sep = "&"
	}
	return baseURL + sep + "cursor=" + url.QueryEscape(cursor)
}

// FormatPostContent escapes post text and turns http(s) URLs, @username mentions, and #topic tags into safe links.
func FormatPostContent(content string) template.HTML {
	var b strings.Builder
	b.Grow(len(content) + 32)

	last := 0
	for _, loc := range postURLPattern.FindAllStringIndex(content, -1) {
		start, end := loc[0], loc[1]
		end = trimTrailingURLPunct(content, start, end)
		rawURL := content[start:end]
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			continue
		}
		writeEscapedWithMentions(&b, content[last:start])
		escapedURL := html.EscapeString(rawURL)
		b.WriteString(`<a href="`)
		b.WriteString(escapedURL)
		b.WriteString(`" target="_blank" rel="noopener noreferrer nofollow">`)
		b.WriteString(escapedURL)
		b.WriteString(`</a>`)
		last = end
	}
	writeEscapedWithMentions(&b, content[last:])
	return template.HTML(b.String())
}

func trimTrailingURLPunct(s string, start, end int) int {
	for end > start {
		ch := s[end-1]
		switch ch {
		case '.', ',', ';', ':', '!', '?':
			end--
		case ')':
			if strings.Count(s[start:end], ")") > strings.Count(s[start:end], "(") {
				end--
			} else {
				return end
			}
		case ']':
			if strings.Count(s[start:end], "]") > strings.Count(s[start:end], "[") {
				end--
			} else {
				return end
			}
		default:
			return end
		}
	}
	return end
}

func writeEscapedWithMentions(b *strings.Builder, chunk string) {
	if chunk == "" {
		return
	}
	pos := 0
	for _, m := range postTokenPattern.FindAllStringSubmatchIndex(chunk, -1) {
		// m[2]:m[3] is the leading boundary char, m[4]:m[5] is @username, m[6]:m[7] is #tag
		prefixEnd := m[3]
		if m[4] >= 0 {
			nameStart, nameEnd := m[4], m[5]
			b.WriteString(html.EscapeString(chunk[pos:prefixEnd]))
			username := chunk[nameStart:nameEnd]
			b.WriteString(`<a href="/u/`)
			b.WriteString(username)
			b.WriteString(`">@`)
			b.WriteString(username)
			b.WriteString(`</a>`)
			pos = nameEnd
			continue
		}
		if m[6] >= 0 {
			tagStart, tagEnd := m[6], m[7]
			rawTag := chunk[tagStart:tagEnd]
			normTag := strings.ToLower(rawTag)
			if strings.HasSuffix(normTag, "-") || !strings.ContainsAny(normTag, "abcdefghijklmnopqrstuvwxyz") {
				continue
			}
			b.WriteString(html.EscapeString(chunk[pos:prefixEnd]))
			b.WriteString(`<a class="inline-tag" href="/tags/`)
			b.WriteString(normTag)
			b.WriteString(`">#`)
			b.WriteString(rawTag)
			b.WriteString(`</a>`)
			pos = tagEnd
		}
	}
	b.WriteString(html.EscapeString(chunk[pos:]))
}
