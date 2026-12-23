package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiterAllow(t *testing.T) {
	l := New(2, 2) // 2 per second, burst 2
	r := httptest.NewRequest(http.MethodGet, "/", nil)

	if !l.Allow(r) {
		t.Fatal("first request should be allowed")
	}
	if !l.Allow(r) {
		t.Fatal("second request should be allowed (burst)")
	}
	if l.Allow(r) {
		t.Fatal("third request should be denied")
	}

	time.Sleep(600 * time.Millisecond)
	if !l.Allow(r) {
		t.Fatal("request after refill should be allowed")
	}
}

func TestLimiterMiddleware(t *testing.T) {
	l := New(1, 1)
	handler := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
}

func TestClientIP(t *testing.T) {
	l := New(1, 1)

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	if got := l.clientIP(r); got != "192.0.2.1" {
		t.Fatalf("expected 192.0.2.1, got %q", got)
	}

	r.Header.Set("X-Forwarded-For", "203.0.113.5, 70.41.3.18")
	// Untrusted peer: XFF must be ignored.
	if got := l.clientIP(r); got != "192.0.2.1" {
		t.Fatalf("expected 192.0.2.1, got %q", got)
	}
}

func TestClientIPTrustedProxy(t *testing.T) {
	l := New(1, 1)
	if err := l.SetTrustedProxies([]string{"10.0.0.0/8"}); err != nil {
		t.Fatalf("set trusted proxies: %v", err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.5, 10.0.0.2")
	// 10.0.0.2 is trusted, so client is the next one to the left.
	if got := l.clientIP(r); got != "203.0.113.5" {
		t.Fatalf("expected 203.0.113.5, got %q", got)
	}
}

func TestClientIPTrustedProxySingleIP(t *testing.T) {
	l := New(1, 1)
	if err := l.SetTrustedProxies([]string{"10.0.0.1"}); err != nil {
		t.Fatalf("set trusted proxies: %v", err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.5")
	if got := l.clientIP(r); got != "203.0.113.5" {
		t.Fatalf("expected 203.0.113.5, got %q", got)
	}
}

func TestClientIPTrustedProxyAllTrusted(t *testing.T) {
	l := New(1, 1)
	if err := l.SetTrustedProxies([]string{"10.0.0.0/8"}); err != nil {
		t.Fatalf("set trusted proxies: %v", err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "10.0.0.2, 10.0.0.3")
	// All entries trusted: fall back to the original client (left-most).
	if got := l.clientIP(r); got != "10.0.0.2" {
		t.Fatalf("expected 10.0.0.2, got %q", got)
	}
}

func TestClientIPInvalidTrustedProxy(t *testing.T) {
	l := New(1, 1)
	if err := l.SetTrustedProxies([]string{"not-a-cidr"}); err == nil {
		t.Fatal("expected error for invalid trusted proxy")
	}
}

func TestClientIPV6(t *testing.T) {
	l := New(1, 1)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "[2001:db8::1]:1234"
	if got := l.clientIP(r); got != "2001:db8::1" {
		t.Fatalf("expected 2001:db8::1, got %q", got)
	}
}
