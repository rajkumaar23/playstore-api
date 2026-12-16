package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"playstore-api/internal/config"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

// --- token bucket ---

func TestTokenBucketAllowsBurstThenDenies(t *testing.T) {
	now := time.Unix(0, 0)
	b := newTokenBucket(1, 3, now) // 1 token/s, burst 3
	for i := 0; i < 3; i++ {
		if ok, _ := b.allow(now); !ok {
			t.Fatalf("request %d within burst was denied", i)
		}
	}
	ok, wait := b.allow(now)
	if ok {
		t.Fatal("request beyond burst was allowed")
	}
	if wait <= 0 {
		t.Errorf("denial should carry a retry-after delay, got %s", wait)
	}
}

func TestTokenBucketRefillsOverTime(t *testing.T) {
	now := time.Unix(0, 0)
	b := newTokenBucket(2, 1, now) // 2 tokens/s, burst 1
	if ok, _ := b.allow(now); !ok {
		t.Fatal("first request was denied")
	}
	if ok, _ := b.allow(now); ok {
		t.Fatal("second immediate request was allowed with an empty bucket")
	}
	if ok, _ := b.allow(now.Add(500 * time.Millisecond)); !ok {
		t.Fatal("refilled token was not granted after 500ms at 2 tokens/s")
	}
}

func TestTokenBucketCapsAtBurstAfterLongIdle(t *testing.T) {
	now := time.Unix(0, 0)
	b := newTokenBucket(1000, 5, now)
	idle := now.Add(time.Hour) // tokens must cap at burst, not accumulate
	allowed := 0
	for i := 0; i < 10; i++ {
		if ok, _ := b.allow(idle); ok {
			allowed++
		}
	}
	if allowed != 5 {
		t.Errorf("expected exactly burst=5 grants after long idle, got %d", allowed)
	}
}

// --- per-IP and global limits ---

func TestRateLimiterPerIPIsolation(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 100, RateLimitGlobalBurst: 1000,
		RateLimitIPRPS: 1, RateLimitIPBurst: 2,
	})
	now := time.Now()
	for i := 0; i < 2; i++ {
		if ok, _ := rl.allow("1.1.1.1", now); !ok {
			t.Fatalf("IP A request %d within its burst was denied", i)
		}
	}
	if ok, _ := rl.allow("1.1.1.1", now); ok {
		t.Fatal("IP A request beyond its burst was allowed")
	}
	if ok, _ := rl.allow("2.2.2.2", now); !ok {
		t.Fatal("IP B was denied by IP A's exhaustion")
	}
}

func TestRateLimiterGlobalCapExhaustsAcrossIPs(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1, RateLimitGlobalBurst: 3,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000, // per-IP effectively unlimited
	})
	now := time.Now()
	for i := 0; i < 3; i++ {
		if ok, _ := rl.allow(fmt.Sprintf("10.0.0.%d", i), now); !ok {
			t.Fatalf("global request %d within burst was denied", i)
		}
	}
	if ok, _ := rl.allow("10.0.0.99", now); ok {
		t.Fatal("a fourth distinct IP bypassed the global cap")
	}
}

func TestRateLimiterDisabledAllowsEverything(t *testing.T) {
	rl := newRateLimiter(&config.Config{RateLimitEnabled: false})
	now := time.Now()
	for i := 0; i < 100; i++ {
		if ok, _ := rl.allow("1.1.1.1", now); !ok {
			t.Fatal("disabled limiter denied a request")
		}
	}
}

func TestRateLimiterSweepsIdleBuckets(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 100000, RateLimitGlobalBurst: 100000,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000,
	})
	now := time.Now()
	for i := 0; i < maxIPBuckets; i++ {
		rl.allow(fmt.Sprintf("10.%d.%d.%d", i/65536, (i/256)%256, i%256), now)
	}
	later := now.Add(ipBucketIdleTTL + time.Minute)
	rl.allow("192.0.2.1:1", later) // over the cap -> sweep of idle buckets
	rl.mu.Lock()
	n := len(rl.ips)
	rl.mu.Unlock()
	if n >= maxIPBuckets {
		t.Errorf("sweep did not reclaim idle buckets: %d still tracked", n)
	}
}

// --- middleware ---

func TestRateLimitMiddlewareRejectsWithRetryAfter(t *testing.T) {
	router := gin.New()
	router.Use(RateLimitMiddleware(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1000, RateLimitGlobalBurst: 1000,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 2,
	}))
	router.GET("/json", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	do := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/json?id=com.example", nil)
		req.RemoteAddr = "9.9.9.9:1234"
		router.ServeHTTP(w, req)
		return w
	}
	if w := do(); w.Code != http.StatusOK {
		t.Fatalf("first request: got %d", w.Code)
	}
	if w := do(); w.Code != http.StatusOK {
		t.Fatalf("second request: got %d", w.Code)
	}
	w := do()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("third request beyond burst: got %d, want 429", w.Code)
	}
	ra := w.Header().Get("Retry-After")
	if ra == "" {
		t.Fatal("429 response missing Retry-After header")
	}
	if secs, err := strconv.Atoi(ra); err != nil || secs < 1 {
		t.Errorf("Retry-After should be a positive number of seconds, got %q", ra)
	}
}

func TestRateLimitMiddlewareExemptsStaticAssets(t *testing.T) {
	router := gin.New()
	router.Use(RateLimitMiddleware(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1, RateLimitGlobalBurst: 1,
		RateLimitIPRPS: 1, RateLimitIPBurst: 1,
	}))
	router.GET("/", func(c *gin.Context) { c.String(http.StatusOK, "landing") })
	router.GET("/json", func(c *gin.Context) { c.String(http.StatusOK, "data") })

	primer := httptest.NewRecorder()
	router.ServeHTTP(primer, httptest.NewRequest(http.MethodGet, "/json?id=x", nil))
	if primer.Code != http.StatusOK {
		t.Fatalf("primer request: got %d", primer.Code)
	}

	landing := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "8.8.8.8:1"
	router.ServeHTTP(landing, req)
	if landing.Code != http.StatusOK {
		t.Fatalf("static asset was rate-limited with the global budget exhausted: got %d", landing.Code)
	}

	dynamic := httptest.NewRecorder()
	router.ServeHTTP(dynamic, httptest.NewRequest(http.MethodGet, "/json?id=y", nil))
	if dynamic.Code != http.StatusTooManyRequests {
		t.Fatalf("dynamic path should be rejected once the budget is gone, got %d", dynamic.Code)
	}
}
