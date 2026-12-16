package api

import (
	"errors"
	"math"
	"net/http"
	"playstore-api/internal/config"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

const (
	// Ceiling on tracked per-IP buckets. Bucket creation happens once per
	// unseen client and idle buckets are reclaimed, so this only caps memory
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

// errGlobalBudget is returned (with a 429 code) when the process-wide
// uncached-request budget is exhausted.
var errGlobalBudget = errors.New("global uncached-request budget exhausted; retry shortly")

type ipEntry struct {
	lim  *rate.Limiter
	last time.Time
}

// rateLimiter pairs a process-wide budget for uncached work — the CPU and
// upstream-exposure protection no client can shape — with per-IP buckets
// that keep one client from consuming the whole admission.
//
// The global budget is spent only on cache misses (acquireGlobal, called
// from the scrape path): cached responses cost microseconds and must not
// deplete the budget that bounds live upstream fetches.
type rateLimiter struct {
	mu      sync.Mutex
	global  *rate.Limiter
	ips     map[string]*ipEntry
	ipRate  rate.Limit
	ipBurst int
	enabled bool
}

func newRateLimiter(cfg *config.Config) *rateLimiter {
	return &rateLimiter{
		global:  rate.NewLimiter(rate.Limit(cfg.RateLimitGlobalRPS), cfg.RateLimitGlobalBurst),
		ips:     map[string]*ipEntry{},
		ipRate:  rate.Limit(cfg.RateLimitIPRPS),
		ipBurst: cfg.RateLimitIPBurst,
		enabled: cfg.RateLimitEnabled,
	}
}

// acquireGlobal spends one unit of the process-wide uncached-request
// budget. Callers on the cache-hit path never reach this.
func (r *rateLimiter) acquireGlobal() bool {
	if !r.enabled {
		return true
	}
	return r.global.Allow()
}

// allowIP admits one request from ip against its per-IP bucket, returning
// the retry delay (floored at one second) on denial.
func (r *rateLimiter) allowIP(ip string, now time.Time) (bool, time.Duration) {
	if !r.enabled {
		return true, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	e, ok := r.ips[ip]
	if !ok {
		if len(r.ips) >= maxIPBuckets {
			for k, old := range r.ips {
				if now.Sub(old.last) > ipBucketIdleTTL {
					delete(r.ips, k)
				}
			}
		}
		e = &ipEntry{lim: rate.NewLimiter(r.ipRate, r.ipBurst), last: now}
		r.ips[ip] = e
	}
	e.last = now
	if e.lim.Allow() {
		return true, 0
	}
	return false, retryAfter(e.lim)
}

// retryAfter estimates the delay until the bucket's next token, floored at
// one second.
func retryAfter(l *rate.Limiter) time.Duration {
	wait := (1 - l.Tokens()) / float64(l.Limit())
	if wait < 1 {
		wait = 1
	}
	return time.Duration(math.Ceil(wait)) * time.Second
}

// RateLimitMiddleware sheds per-IP load before any work happens. The global
// uncached-request budget is spent deeper in the handler, on the cache-miss
// path where the cost is actually incurred. Client identity comes from gin's
// ClientIP, which honours the proxy chain Caddy establishes. A spoofed
// X-Forwarded-For can spread requests across per-IP buckets but cannot
// raise the global budget.
func RateLimitMiddleware(rl *rateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rateLimitExempt[c.FullPath()] {
			c.Next()
			return
		}
		ok, wait := rl.allowIP(c.ClientIP(), time.Now())
		if !ok {
			c.Header("Retry-After", strconv.Itoa(int(wait.Seconds())))
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded, retry shortly"})
			c.Abort()
			return
		}
		c.Next()
	}
}
