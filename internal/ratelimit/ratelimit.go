package ratelimit

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const defaultMaxEntries = 10000

type entry struct {
	count   int
	resetAt time.Time
}

type Limiter struct {
	mu         sync.Mutex
	entries    map[string]*entry
	limit      int
	window     time.Duration
	maxEntries int
}

func New(limit int, window time.Duration) *Limiter {
	l := &Limiter{
		entries:    make(map[string]*entry),
		limit:      limit,
		window:     window,
		maxEntries: defaultMaxEntries,
	}
	go l.cleanup()
	return l
}

func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	e, ok := l.entries[key]
	if !ok || now.After(e.resetAt) {
		if !ok && l.maxEntries > 0 && len(l.entries) >= l.maxEntries {
			l.evictOneLocked(now)
		}
		l.entries[key] = &entry{count: 1, resetAt: now.Add(l.window)}
		return true
	}
	e.count++
	return e.count <= l.limit
}

func (l *Limiter) evictOneLocked(now time.Time) {
	var oldestKey string
	var oldestReset time.Time
	for k, e := range l.entries {
		if now.After(e.resetAt) {
			delete(l.entries, k)
		} else if oldestKey == "" || e.resetAt.Before(oldestReset) {
			oldestKey = k
			oldestReset = e.resetAt
		}
	}
	if len(l.entries) >= l.maxEntries && oldestKey != "" {
		delete(l.entries, oldestKey)
	}
}

func (l *Limiter) cleanup() {
	interval := l.window
	if interval > time.Minute {
		interval = time.Minute
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	for {
		time.Sleep(interval)
		l.mu.Lock()
		now := time.Now()
		for k, e := range l.entries {
			if now.After(e.resetAt) {
				delete(l.entries, k)
			}
		}
		l.mu.Unlock()
	}
}

// ClientIP extracts the real client IP. On direct Cloud Run / Google Frontend,
// clients control any leading X-Forwarded-For values while the load balancer
// appends the actual connecting client IP to the rightmost position.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			if candidate != "" && net.ParseIP(candidate) != nil {
				return candidate
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func clientIP(r *http.Request) string {
	return ClientIP(r)
}

func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := ClientIP(r)
		if !l.Allow(key) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
