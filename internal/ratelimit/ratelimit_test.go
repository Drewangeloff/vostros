package ratelimit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiter_Allow(t *testing.T) {
	l := New(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.Allow("key1") {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if l.Allow("key1") {
		t.Fatal("4th request should be rate limited")
	}
	if !l.Allow("key2") {
		t.Fatal("different key should be allowed")
	}
}

func TestLimiter_WindowReset(t *testing.T) {
	l := New(1, 50*time.Millisecond)
	if !l.Allow("k") {
		t.Fatal("first request should be allowed")
	}
	if l.Allow("k") {
		t.Fatal("second request should be limited")
	}
	time.Sleep(60 * time.Millisecond)
	if !l.Allow("k") {
		t.Fatal("request after window reset should be allowed")
	}
}

func TestLimiter_BoundedMaxEntries(t *testing.T) {
	l := New(2, time.Hour)
	l.maxEntries = 10
	for i := 0; i < 25; i++ {
		l.Allow(fmt.Sprintf("198.51.100.%d", i))
	}
	l.mu.Lock()
	n := len(l.entries)
	l.mu.Unlock()
	if n > 10 {
		t.Fatalf("entries exceeded cap: got %d, max 10", n)
	}
}

func TestClientIP_RightmostValidXFF(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "198.51.100.99, 203.0.113.7")
	ip := clientIP(r)
	if ip != "203.0.113.7" {
		t.Fatalf("expected rightmost GFE IP 203.0.113.7, got %s", ip)
	}
}

func TestClientIP_SingleXFF(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "5.6.7.8")
	ip := clientIP(r)
	if ip != "5.6.7.8" {
		t.Fatalf("expected 5.6.7.8, got %s", ip)
	}
}

func TestClientIP_NoXFF(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.168.1.1:12345"
	ip := clientIP(r)
	if ip != "192.168.1.1" {
		t.Fatalf("expected 192.168.1.1, got %s", ip)
	}
}

func TestClientIP_SpoofedLeadingXFFIgnored(t *testing.T) {
	// Client injects spoofed leading XFF values; GFE appends the real client IP last.
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "spoofed-value, 10.9.8.7, 1.2.3.4")
	ip := clientIP(r)
	if ip != "1.2.3.4" {
		t.Fatalf("expected 1.2.3.4, got %s", ip)
	}

	// Malformed-only XFF falls back safely to RemoteAddr.
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.RemoteAddr = "192.0.2.55:443"
	r2.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := clientIP(r2); got != "192.0.2.55" {
		t.Fatalf("expected fallback 192.0.2.55, got %s", got)
	}
}

func TestMiddleware_Returns429(t *testing.T) {
	l := New(1, time.Minute)
	handler := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", w.Code)
	}
}
