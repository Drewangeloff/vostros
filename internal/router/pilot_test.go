package router

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPilotRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Cookie", "Authorization", "Referer"} {
			if r.Header.Get(name) != "" {
				t.Errorf("forwarded %s", name)
			}
		}
		w.Header().Set("Set-Cookie", "unwanted=true")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, r.URL.RequestURI())
	}))
	defer upstream.Close()
	mux := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner := http.NewServeMux()
		handler := newPilotHandler(upstream.URL)
		inner.Handle("GET /pilot", handler)
		inner.Handle("GET /pilot/", handler)
		inner.ServeHTTP(w, r)
	}))
	for _, test := range []struct {
		path, expected string
		status         int
	}{
		{"/pilot", "/pilot/", 308},
		{"/pilot?mode=review", "/pilot/?mode=review", 308},
		{"/pilot/", "/", 200},
		{"/pilot/app.js", "/app.js", 200},
		{"/pilot/cards.csv?v=2", "/cards.csv?v=2", 200},
	} {
		t.Run(test.path, func(t *testing.T) {
			r := httptest.NewRequest("GET", test.path, nil)
			r.Header.Set("Cookie", "session=private")
			r.Header.Set("Authorization", "Bearer private")
			r.Header.Set("Referer", "https://vostros.net/inbox")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != test.status {
				t.Fatalf("status %d, want %d", w.Code, test.status)
			}
			if w.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
				t.Fatal("missing noindex")
			}
			for _, single := range []string{"X-Robots-Tag", "Referrer-Policy", "X-Content-Type-Options"} {
				if vals := w.Header().Values(single); len(vals) != 1 {
					t.Fatalf("duplicate or missing %s header: %v", single, vals)
				}
			}
			if w.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("unexpected Referrer-Policy: %q", w.Header().Get("Referrer-Policy"))
			}
			if w.Header().Get("Set-Cookie") != "" {
				t.Fatal("upstream cookie leaked")
			}
			if test.status == 308 {
				if w.Header().Get("Location") != test.expected {
					t.Fatal("incorrect redirect")
				}
			} else if w.Body.String() != test.expected {
				t.Fatalf("path %q, want %q", w.Body.String(), test.expected)
			}
		})
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/pilot/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatal("POST should not be proxied")
	}
}

func TestPilotUpstreamUnavailable(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstream.Close()
	w := httptest.NewRecorder()
	newPilotHandler(upstream.URL).ServeHTTP(w, httptest.NewRequest("GET", "/pilot/", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", w.Code)
	}
	if w.Header().Get("X-Robots-Tag") == "" {
		t.Fatal("error should not be indexed")
	}
}
