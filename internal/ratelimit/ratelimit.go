// Package ratelimit is the token-bucket policy, one bucket per client address.
// Applying it to an HTTP request is internal/middleware. A bucket that has
// refilled is dropped, which bounds memory without granting extra requests.
package ratelimit

import (
	"math"
	"sync"
	"time"
)

const cleanupInterval = time.Minute

// RateLimiter allows each client a number of requests per window, using one token
// bucket per client. A client may spend up to burst requests at once.
type RateLimiter struct {
	limits map[string]*TokenBucket
	mu     sync.RWMutex

	defaultRate     float64
	defaultCapacity float64
	stopChan        chan struct{}
	stopped         sync.Once
}

type TokenBucket struct {
	tokens    float64
	capacity  float64
	rate      float64
	lastCheck time.Time
	mu        sync.Mutex
}

// NewRateLimiter requires positive arguments; configuration validation ensures
// this for every enabled policy.
func NewRateLimiter(requests, burst int32, window time.Duration) *RateLimiter {
	rl := &RateLimiter{
		limits:          make(map[string]*TokenBucket),
		defaultRate:     float64(requests) / window.Seconds(),
		defaultCapacity: float64(burst),
		stopChan:        make(chan struct{}),
	}
	go rl.cleanupLoop()
	return rl
}

func (rl *RateLimiter) Stop() {
	rl.stopped.Do(func() {
		close(rl.stopChan)
	})
}

func (rl *RateLimiter) cleanupLoop() {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			rl.mu.Lock()
			// A refilled bucket equals a new one, so dropping it bounds memory
			// without giving the client extra requests.
			for key, bucket := range rl.limits {
				bucket.mu.Lock()
				if bucket.tokens+time.Since(bucket.lastCheck).Seconds()*bucket.rate >= bucket.capacity {
					delete(rl.limits, key)
				}
				bucket.mu.Unlock()
			}
			rl.mu.Unlock()
		case <-rl.stopChan:
			return
		}
	}
}

func (rl *RateLimiter) getBucket(ip string) *TokenBucket {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	bucket, exists := rl.limits[ip]
	if exists {
		return bucket
	}

	bucket = &TokenBucket{
		tokens:    rl.defaultCapacity,
		capacity:  rl.defaultCapacity,
		rate:      rl.defaultRate,
		lastCheck: time.Now(),
	}
	rl.limits[ip] = bucket
	return bucket
}

func (rl *RateLimiter) Allow(ip string) bool {
	allowed, _ := rl.AllowWithRetryAfter(ip)
	return allowed
}

// AllowWithRetryAfter decides like Allow. When the request is blocked, it also
// returns how long the client must wait until a request will be allowed again,
// rounded up to whole seconds and at least one second. The wait comes from the
// same look at the bucket as the decision.
func (rl *RateLimiter) AllowWithRetryAfter(ip string) (bool, time.Duration) {
	b := rl.getBucket(ip)
	b.mu.Lock()
	defer b.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(b.lastCheck).Seconds()
	b.lastCheck = now

	// Refill lazily on access instead of maintaining a timer per client. This
	// keeps idle identities cheap while preserving token-bucket burst behavior.
	b.tokens += elapsed * b.rate
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}

	if b.tokens >= 1 {
		b.tokens -= 1
		return true, 0
	}
	// Round up so that a client which waits this long is not blocked again.
	// The small tolerance keeps floating-point noise from adding a whole second.
	seconds := math.Ceil((1-b.tokens)/b.rate - 1e-9)
	if seconds < 1 {
		seconds = 1
	}
	return false, time.Duration(seconds) * time.Second
}
