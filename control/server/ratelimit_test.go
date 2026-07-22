package server

import (
	"testing"
	"time"
)

func TestRateLimiterRefillsPerSource(t *testing.T) {
	limiter := NewRateLimiter(2, 2)
	now := time.Date(2026, 7, 22, 3, 0, 0, 0, time.UTC)
	limiter.now = func() time.Time { return now }
	if !limiter.Allow("relay-a") || !limiter.Allow("relay-a") || limiter.Allow("relay-a") {
		t.Fatal("unexpected initial token bucket behavior")
	}
	if !limiter.Allow("relay-b") {
		t.Fatal("one source exhausted another source's bucket")
	}
	now = now.Add(500 * time.Millisecond)
	if !limiter.Allow("relay-a") {
		t.Fatal("token bucket did not refill")
	}
}
