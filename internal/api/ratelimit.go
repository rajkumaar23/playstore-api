package api

import (
	"math"
	"net/http"
	"playstore-api/internal/config"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// Ceiling on tracked per-IP buckets. Bucket creation is bounded by the
	// global limit and idle buckets are reclaimed, so this only caps memory
	// under adversarial X-Forwarded-For rotation.
	maxIPBuckets = 8192
	// A per-IP bucket untouched for this long is reclaimed by the sweeper.
	ipBucketIdleTTL = 10 * time.Minute
)

// rateLimitExempt routes cost no upstream work (static assets), so they
// never consume a client's budget — a browser loading the landing page
// fetches several of them at once.
var rateLimitExempt = map[string]bool{
	"/":                     true,
	"/favicon.ico":          true,
	"/favicon.svg":          true,
	"/apple-touch-icon.png": true,
	"/og-cover.png":         true,
}

// tokenBucket is a classic token bucket with an injected clock so tests can
// advance time deterministically.
type tokenBucket struct {
	rate   float64 // tokens per second
	burst  float64
	tokens float64
	last   time.Time
}

func newTokenBucket(rate, burst float64, now time.Time) *tokenBucket {
	return &tokenBucket{rate: rate, burst: burst, tokens: burst, last: now}
}

// allow consumes one token if available. On denial it returns the delay
// until the next token arrives (floored at one second) for Retry-After.
func (b *tokenBucket) allow(now time.Time) (bool, time.Duration) {
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(b.burst, b.tokens+elapsed*b.rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := math.Ceil((1 - b.tokens) / b.rate)
	if wait < 1 {
		wait = 1
	}
	return false, time.Duration(wait) * time.Second
}

// rateLimiter pairs a process-wide bucket — the CPU and upstream-exposure
// protection no client can shape — with per-IP buckets that keep one client
// from consuming the whole budget.
type rateLimiter struct {
	mu      sync.Mutex
	global  *tokenBucket
	ips     map[string]*tokenBucket
	ipRate  float64
	ipBurst float64
	enabled bool
}

func newRateLimiter(cfg *config.Config) *rateLimiter {
	return &rateLimiter{
		global:  newTokenBucket(float64(cfg.RateLimitGlobalRPS), float64(cfg.RateLimitGlobalBurst), time.Now()),
		ips:     map[string]*tokenBucket{},
		ipRate:  float64(cfg.RateLimitIPRPS),
		ipBurst: float64(cfg.RateLimitIPBurst),
		enabled: cfg.RateLimitEnabled,
	}
}

func (r *rateLimiter) allow(ip string, now time.Time) (bool, time.Duration) {
	if !r.enabled {
		return true, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	ok, wait := r.global.allow(now)
	if !ok {
		return false, wait
	}

	b, ok := r.ips[ip]
	if !ok {
		if len(r.ips) >= maxIPBuckets {
			for k, eb := range r.ips {
				if now.Sub(eb.last) > ipBucketIdleTTL {
					delete(r.ips, k)
				}
			}
		}
		b = newTokenBucket(r.ipRate, r.ipBurst, now)
		r.ips[ip] = b
	}
	return b.allow(now)
}

// RateLimitMiddleware sheds load before any scrape work happens. Client
// identity comes from gin's ClientIP, which honours the proxy chain Caddy
// establishes. A spoofed X-Forwarded-For can spread requests across
// per-IP buckets but cannot bypass the global one.
func RateLimitMiddleware(cfg *config.Config) gin.HandlerFunc {
	rl := newRateLimiter(cfg)
	return func(c *gin.Context) {
		if !cfg.RateLimitEnabled || rateLimitExempt[c.FullPath()] {
			c.Next()
			return
		}
		ok, wait := rl.allow(c.ClientIP(), time.Now())
		if !ok {
			c.Header("Retry-After", strconv.Itoa(int(wait.Seconds())))
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded, retry shortly"})
			c.Abort()
			return
		}
		c.Next()
	}
}
