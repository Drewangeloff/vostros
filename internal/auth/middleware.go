package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/repository"
)

type Middleware struct {
	auth *Service
	repo repository.Repository
}

func NewMiddleware(auth *Service, repo repository.Repository) *Middleware {
	return &Middleware{auth: auth, repo: repo}
}

// OptionalAuth extracts user from Bearer token or cookie if present, enforcing banned-account checks.
func (m *Middleware) OptionalAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenStr, fromCookie := extractToken(r)
		if tokenStr == "" {
			next.ServeHTTP(w, r)
			return
		}

		// Check if this is an API token (vst_ prefix) rather than a JWT
		if strings.HasPrefix(tokenStr, "vst_") {
			hash := sha256.Sum256([]byte(tokenStr))
			hashHex := hex.EncodeToString(hash[:])
			apiToken, err := m.repo.GetAPITokenByHash(r.Context(), hashHex)
			if err != nil || apiToken == nil {
				next.ServeHTTP(w, r)
				return
			}
			user, err := m.repo.GetUserByID(r.Context(), apiToken.UserID)
			if err != nil || user == nil {
				next.ServeHTTP(w, r)
				return
			}
			if user.Role == "banned" {
				if fromCookie {
					clearAccessCookie(w)
				}
				next.ServeHTTP(w, r.WithContext(ctxutil.SetBanned(r.Context())))
				return
			}
			// Debounce last_used writes to at most once per minute with a strict timeout
			if apiToken.LastUsed == nil || time.Since(*apiToken.LastUsed) >= time.Minute {
				go func(tokenID string) {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					_ = m.repo.TouchAPIToken(ctx, tokenID)
				}(apiToken.ID)
			}
			ctx := ctxutil.SetUser(r.Context(), user)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		claims, err := m.auth.ValidateToken(tokenStr)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}

		user, err := m.repo.GetUserByID(r.Context(), claims.UserID)
		if err != nil || user == nil {
			next.ServeHTTP(w, r)
			return
		}
		if user.Role == "banned" {
			if fromCookie {
				clearAccessCookie(w)
			}
			next.ServeHTTP(w, r.WithContext(ctxutil.SetBanned(r.Context())))
			return
		}

		// Sliding window: if cookie-based token expires in < 5 min, auto-refresh
		if fromCookie {
			if claims.ExpiresAt != nil && time.Until(claims.ExpiresAt.Time) < 5*time.Minute {
				if newToken, err := m.auth.CreateAccessToken(user.ID, user.Username, user.Role); err == nil {
					http.SetCookie(w, &http.Cookie{
						Name:     "access_token",
						Value:    newToken,
						Path:     "/",
						MaxAge:   900,
						HttpOnly: true,
						Secure:   true,
						SameSite: http.SameSiteLaxMode,
					})
				}
			}
		}

		ctx := ctxutil.SetUser(r.Context(), user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireAuth rejects unauthenticated or suspended requests.
func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := ctxutil.GetUser(r.Context())
		if user == nil {
			wantsJSON := strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(r.Header.Get("Accept"), "application/json")
			if ctxutil.IsBanned(r.Context()) {
				if wantsJSON {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					w.Write([]byte(`{"error":"account suspended"}`))
				} else {
					http.Error(w, "Account suspended", http.StatusForbidden)
				}
				return
			}
			if wantsJSON {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"unauthorized"}`))
			} else {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clearAccessCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "access_token",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func extractToken(r *http.Request) (token string, fromCookie bool) {
	// Check Authorization header first (API clients)
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		if strings.HasPrefix(authHeader, "Bearer ") {
			return strings.TrimPrefix(authHeader, "Bearer "), false
		}
	}
	// Never accept ambient browser cookies for state-changing /api/ mutations or /mcp endpoints (Bearer-only).
	isSafe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	if strings.HasPrefix(r.URL.Path, "/mcp") || (strings.HasPrefix(r.URL.Path, "/api/") && !isSafe) {
		return "", false
	}
	if cookie, err := r.Cookie("access_token"); err == nil {
		return cookie.Value, true
	}
	return "", false
}
