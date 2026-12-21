package router

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// Keep the study app on the Vostros origin while it remains independently deployed.
func newPilotHandler(origin string) http.Handler {
	target, err := url.Parse(origin)
	if err != nil || target.Host == "" {
		panic("invalid pilot origin")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 20 * time.Second
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			// Vostros credentials and referring pages are irrelevant to static study assets.
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Referer")
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Set-Cookie")
			// Avoid duplicating headers already set by outer Vostros securityHeaders middleware.
			r.Header.Del("X-Content-Type-Options")
			r.Header.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
			r.Header.Set("Referrer-Policy", "no-referrer")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Error(w, "Study app temporarily unavailable. Please try again.", http.StatusBadGateway)
		},
	}
	assets := http.StripPrefix("/pilot", proxy)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pilot" {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
			w.Header().Set("Referrer-Policy", "no-referrer")
			destination := "/pilot/"
			if r.URL.RawQuery != "" {
				destination += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, destination, http.StatusPermanentRedirect)
			return
		}
		// Clear outer Referrer-Policy so ReverseProxy sets exactly one no-referrer header.
		w.Header().Del("Referrer-Policy")
		assets.ServeHTTP(w, r)
	})
}
