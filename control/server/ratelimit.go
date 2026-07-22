package server

import (
	"sync"
	"time"
)

type rateBucket struct {
	tokens float64
	last   time.Time
}

// RateLimiter is a per-source token bucket used for the internal ticket
// introspection endpoint. It is intentionally local to each coordinator.
type RateLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	now     func() time.Time
	buckets map[string]rateBucket
}

func NewRateLimiter(ratePerSecond, burst int) *RateLimiter {
	if ratePerSecond <= 0 {
		ratePerSecond = 200
	}
	if burst < ratePerSecond {
		burst = ratePerSecond
	}
	return &RateLimiter{
		rate: float64(ratePerSecond), burst: float64(burst),
		now: time.Now, buckets: make(map[string]rateBucket),
	}
}

func (l *RateLimiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bucket, exists := l.buckets[key]
	if !exists {
		bucket = rateBucket{tokens: l.burst, last: now}
	} else {
		bucket.tokens += now.Sub(bucket.last).Seconds() * l.rate
		if bucket.tokens > l.burst {
			bucket.tokens = l.burst
		}
		bucket.last = now
	}
	allowed := bucket.tokens >= 1
	if allowed {
		bucket.tokens--
	}
	l.buckets[key] = bucket
	if len(l.buckets) > 4096 {
		for bucketKey, value := range l.buckets {
			if now.Sub(value.last) > 10*time.Minute {
				delete(l.buckets, bucketKey)
			}
		}
	}
	return allowed
}
