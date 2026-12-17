package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"playstore-api/internal/config"
	"playstore-api/internal/scraper"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

// --- per-IP and global budget (registry logic) ---

func TestRateLimiterPerIPIsolation(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 100, RateLimitGlobalBurst: 100,
		RateLimitIPRPS: 10, RateLimitIPBurst: 2,
	})
	now := time.Now()
	for i := 0; i < 2; i++ {
		if ok, _ := rl.allowIP("1.1.1.1", now); !ok {
			t.Fatalf("IP A request %d within its burst was denied", i)
		}
	}
	if ok, _ := rl.allowIP("1.1.1.1", now); ok {
		t.Fatal("IP A request beyond its burst was allowed")
	}
	if ok, _ := rl.allowIP("2.2.2.2", now); !ok {
		t.Fatal("IP B was denied by IP A's exhaustion")
	}
}

func TestRateLimiterGlobalCapExhaustsAcrossIPs(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1, RateLimitGlobalBurst: 3,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000,
	})
	for i := 0; i < 3; i++ {
		if !rl.acquireGlobal() {
			t.Fatalf("global request %d within burst was denied", i)
		}
	}
	if rl.acquireGlobal() {
		t.Fatal("a 4th acquire bypassed the global budget")
	}
}

func TestRateLimiterDisabledAllowsEverything(t *testing.T) {
	rl := newRateLimiter(&config.Config{RateLimitEnabled: false})
	now := time.Now()
	for i := 0; i < 100; i++ {
		if ok, _ := rl.allowIP("1.1.1.1", now); !ok {
			t.Fatal("disabled limiter denied a request")
		}
	}
	if !rl.acquireGlobal() {
		t.Fatal("disabled limiter denied a global acquire")
	}
}

func TestRateLimiterSweepsIdleBuckets(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 100000, RateLimitGlobalBurst: 100000,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000,
	})
	now := time.Now()
	for i := 0; i < maxIPBuckets; i++ {
		rl.allowIP(fmt.Sprintf("10.%d.%d.%d", i/65536, (i/256)%256, i%256), now)
	}
	later := now.Add(ipBucketIdleTTL + time.Minute)
	rl.allowIP("192.0.2.1", later)
	rl.mu.Lock()
	n := len(rl.ips)
	rl.mu.Unlock()
	if n >= maxIPBuckets {
		t.Errorf("sweep did not reclaim idle buckets: %d still tracked", n)
	}
}

// --- middleware ---

func TestRateLimitMiddlewareRejectsWithRetryAfter(t *testing.T) {
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1000, RateLimitGlobalBurst: 1000,
		RateLimitIPRPS: 10, RateLimitIPBurst: 2,
	})
	router := gin.New()
	router.Use(RateLimitMiddleware(rl))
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
	rl := newRateLimiter(&config.Config{
		RateLimitEnabled: true, RateLimitGlobalRPS: 1000, RateLimitGlobalBurst: 1000,
		RateLimitIPRPS: 10, RateLimitIPBurst: 1,
	})
	router := gin.New()
	router.Use(RateLimitMiddleware(rl))
	router.GET("/", func(c *gin.Context) { c.String(http.StatusOK, "landing") })
	router.GET("/json", func(c *gin.Context) { c.String(http.StatusOK, "data") })

	first := httptest.NewRecorder()
	router.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/json?id=x", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("primer request: got %d", first.Code)
	}
	second := httptest.NewRecorder()
	router.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/json?id=y", nil))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second dynamic request: got %d, want 429", second.Code)
	}

	// Static assets never consume the per-IP budget.
	landing := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "8.8.8.8:1"
	router.ServeHTTP(landing, req)
	if landing.Code != http.StatusOK {
		t.Fatalf("static asset was rate-limited: got %d", landing.Code)
	}
}

// --- miss-charging: only uncached work spends the global budget ---

func TestCacheHitDoesNotSpendGlobalBudget(t *testing.T) {
	st := &stubOrigin{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(pageHTML()))
	}}
	s := scraper.NewPlaystoreScraper().WithTransport(st)
	fc := newFakeCache()
	h := NewHandler(s, fc, &config.Config{
		DefaultGeoLocation: "US", CacheTTL: time.Hour,
		RateLimitEnabled: true, RateLimitGlobalRPS: 1, RateLimitGlobalBurst: 1,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000,
	})

	// First miss spends the single global unit and is served.
	w1, c1 := newGET("/json?id=com.example&gl=US")
	h.GetAllData(c1)
	if w1.Code != http.StatusOK {
		t.Fatalf("first miss: got %d", w1.Code)
	}

	// A second distinct package (miss) is shed: the budget is exhausted.
	w2, c2 := newGET("/json?id=com.other&gl=US")
	h.GetAllData(c2)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("second miss with exhausted budget: got %d, want 429", w2.Code)
	}
	if st.count() != 1 {
		t.Errorf("shed request dialed the origin: %d dials", st.count())
	}

	// The cached package is served freely — hits do not spend the budget.
	w3, c3 := newGET("/json?id=com.example&gl=US")
	h.GetAllData(c3)
	if w3.Code != http.StatusOK {
		t.Fatalf("cached hit with exhausted budget: got %d, want 200", w3.Code)
	}
}

func TestConcurrentMissesShareOneBudgetUnit(t *testing.T) {
	release := make(chan struct{})
	st := &stubOrigin{handler: func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte(pageHTML()))
	}}
	s := scraper.NewPlaystoreScraper().WithTransport(st)
	fc := newFakeCache()
	h := NewHandler(s, fc, &config.Config{
		DefaultGeoLocation: "US", CacheTTL: time.Hour,
		RateLimitEnabled: true, RateLimitGlobalRPS: 100, RateLimitGlobalBurst: 2,
		RateLimitIPRPS: 1000, RateLimitIPBurst: 1000,
	})

	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w, c := newGET("/json?id=com.same&gl=US")
			h.GetAllData(c)
			codes[i] = w.Code
		}(i)
	}
	time.Sleep(50 * time.Millisecond) // let all callers join the single flight
	close(release)
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("caller %d: got %d want 200", i, code)
		}
	}
	if st.count() != 1 {
		t.Errorf("origin dialed %d times, want 1", st.count())
	}
	if !h.lim.acquireGlobal() {
		t.Error("concurrent misses consumed more than one budget unit")
	}
}
