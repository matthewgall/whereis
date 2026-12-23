// Package ratelimit provides a simple in-memory per-IP token-bucket rate limiter.
package ratelimit

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Limiter tracks per-IP token buckets.
type Limiter struct {
	mu       sync.Mutex
	buckets  map[string]*bucket
	rate     float64 // tokens added per second
	capacity int64   // maximum bucket size
	trusted  []*net.IPNet
}

type bucket struct {
	tokens    float64
	lastCheck time.Time
}

// New creates a limiter that allows `rate` requests per second with a burst of `burst`.
func New(rate float64, burst int) *Limiter {
	if rate <= 0 {
		rate = 1
	}
	if burst <= 0 {
		burst = 1
	}
	return &Limiter{
		buckets:  make(map[string]*bucket),
		rate:     rate,
		capacity: int64(burst),
	}
}

// SetTrustedProxies configures the CIDR ranges that are allowed to supply
// X-Forwarded-For / X-Real-Ip headers. When the list is empty (the default)
// those headers are ignored and the TCP peer address is used.
func (l *Limiter) SetTrustedProxies(proxies []string) error {
	nets := make([]*net.IPNet, 0, len(proxies))
	for _, p := range proxies {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Allow plain IPs as /32 (IPv4) or /128 (IPv6).
		if !strings.Contains(p, "/") {
			ip := net.ParseIP(p)
			if ip == nil {
				return fmt.Errorf("invalid trusted proxy %q", p)
			}
			if ip.To4() != nil {
				p += "/32"
			} else {
				p += "/128"
			}
		}
		_, n, err := net.ParseCIDR(p)
		if err != nil {
			return fmt.Errorf("invalid trusted proxy CIDR %q: %w", p, err)
		}
		nets = append(nets, n)
	}
	l.mu.Lock()
	l.trusted = nets
	l.mu.Unlock()
	return nil
}

// Allow reports whether the request from r is within the rate limit.
func (l *Limiter) Allow(r *http.Request) bool {
	ip := l.clientIP(r)
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	b, ok := l.buckets[ip]
	if !ok {
		b = &bucket{}
		l.buckets[ip] = b
	}

	elapsed := now.Sub(b.lastCheck).Seconds()
	b.lastCheck = now
	b.tokens += elapsed * l.rate
	if b.tokens > float64(l.capacity) {
		b.tokens = float64(l.capacity)
	}

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Middleware returns HTTP middleware that rejects requests over the limit.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.Allow(r) {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP returns the request IP without the port.
// X-Forwarded-For and X-Real-Ip are only consulted when the immediate peer is
// in the configured trusted-proxy list.
func (l *Limiter) clientIP(r *http.Request) string {
	peer := remoteHost(r.RemoteAddr)
	if !l.isTrusted(peer) {
		return peer
	}

	// Walk X-Forwarded-For from right (closest to server) to left, stopping at
	// the first untrusted address. This handles chains of trusted proxies.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := strings.TrimSpace(parts[i])
			if ip == "" {
				continue
			}
			if !l.isTrusted(ip) {
				return ip
			}
		}
		// Every entry was trusted; return the original client (left-most).
		if first := strings.TrimSpace(parts[0]); first != "" {
			return first
		}
	}

	if xri := r.Header.Get("X-Real-Ip"); xri != "" {
		ip := strings.TrimSpace(xri)
		if !l.isTrusted(ip) {
			return ip
		}
	}

	return peer
}

func (l *Limiter) isTrusted(addr string) bool {
	if len(l.trusted) == 0 {
		return false
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	for _, n := range l.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}
