package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"playstore-api/internal/config"
	"playstore-api/internal/scraper"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func statsTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newStatsTestHandler(t *testing.T, hash string) (*Handler, *fakeCache) {
	t.Helper()
	fc := newFakeCache()
	h := NewHandler(scraper.NewPlaystoreScraper(), fc, &config.Config{
		DefaultGeoLocation: "US",
		CacheTTL:           time.Hour,
		RateLimitEnabled:   false,
		StatsTokenHash:     hash,
	})
	return h, fc
}

func newPOSTWithAuth(path, body string, headers map[string]string) (*httptest.ResponseRecorder, *gin.Context) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	return w, c
}

func validStatsPayload() string {
	return `{
		"generatedAt": "2026-12-21T07:05:00Z",
		"window": "24h",
		"requests24h": 702144,
		"requestsPerSec": 7.72,
		"successRatePct": 94.78,
		"cacheHitRatePct": 46.3,
		"p95LatencyMs": 302.3,
		"upPct": 99.99
	}`
}

func TestStatsGetMissingSnapshotIs503(t *testing.T) {
	h, _ := newStatsTestHandler(t, statsTokenHash("token"))
	w, c := newGET("/stats")
	h.GetStats(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing snapshot: got %d, want 503", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("missing snapshot Cache-Control: got %q want no-store", cc)
	}
}

func TestStatsPostRejectsBadTokens(t *testing.T) {
	token := "playstore-stats-test-token"
	h, fc := newStatsTestHandler(t, statsTokenHash(token))
	cases := []struct {
		name string
		auth string
	}{
		{"missing", ""},
		{"wrong scheme", "Basic " + token},
		{"wrong token", "Bearer wrong-token"},
		{"empty bearer", "Bearer "},
	}
	for _, tc := range cases {
		headers := map[string]string{}
		if tc.auth != "" {
			headers["Authorization"] = tc.auth
		}
		w, c := newPOSTWithAuth("/stats", validStatsPayload(), headers)
		h.PostStats(c)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s auth: got %d, want 401", tc.name, w.Code)
		}
	}
	if _, ok := fc.ttlFor(statsCacheKey); ok {
		t.Error("unauthorized POST wrote the stats key")
	}
}

func TestStatsPostDisabledWhenHashMalformedOrEmpty(t *testing.T) {
	for _, hash := range []string{"", "nothex", "00"} {
		h, _ := newStatsTestHandler(t, hash)
		w, c := newPOSTWithAuth("/stats", validStatsPayload(),
			map[string]string{"Authorization": "Bearer any-token"})
		h.PostStats(c)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("hash %q: got %d, want 401", hash, w.Code)
		}
	}
}

func TestStatsPostRejectsInvalidPayloads(t *testing.T) {
	token := "playstore-stats-test-token"
	h, fc := newStatsTestHandler(t, statsTokenHash(token))
	cases := []struct {
		name string
		body string
	}{
		{"unknown field", `{"generatedAt":"2026-12-21T07:05:00Z","window":"24h","requests24h":1,"requestsPerSec":0,"successRatePct":0,"cacheHitRatePct":0,"p95LatencyMs":0,"upPct":0,"secret":"x"}`},
		{"wrong window", strings.Replace(validStatsPayload(), `"window": "24h"`, `"window": "7d"`, 1)},
		{"bad timestamp", strings.Replace(validStatsPayload(), `"2026-12-21T07:05:00Z"`, `"not-a-time"`, 1)},
		{"percent out of range", strings.Replace(validStatsPayload(), `"successRatePct": 94.78`, `"successRatePct": 150`, 1)},
		{"negative requests", strings.Replace(validStatsPayload(), `"requests24h": 702144`, `"requests24h": -1`, 1)},
		{"trailing json", validStatsPayload() + `{}`},
		{"oversized", strings.Repeat(" ", statsMaxBodyBytes) + validStatsPayload()},
	}
	for _, tc := range cases {
		w, c := newPOSTWithAuth("/stats", tc.body,
			map[string]string{"Authorization": "Bearer " + token})
		h.PostStats(c)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", tc.name, w.Code)
		}
	}
	if _, ok := fc.ttlFor(statsCacheKey); ok {
		t.Error("invalid POST wrote the stats key")
	}
}

func TestStatsPostStoresSnapshotWithNoExpiryAndGetServesIt(t *testing.T) {
	token := "playstore-stats-test-token"
	h, fc := newStatsTestHandler(t, statsTokenHash(token))
	w, c := newPOSTWithAuth("/stats", validStatsPayload(),
		map[string]string{"Authorization": "Bearer " + token})
	h.PostStats(c)
	if w.Code != http.StatusOK {
		t.Fatalf("valid POST: got %d: %s", w.Code, w.Body.String())
	}
	ttl, ok := fc.ttlFor(statsCacheKey)
	if !ok {
		t.Fatal("POST did not store the stats key")
	}
	if ttl != 0 {
		t.Errorf("stats key TTL: got %s, want no expiry", ttl)
	}

	w, c = newGET("/stats")
	h.GetStats(c)
	if w.Code != http.StatusOK {
		t.Fatalf("GET stored snapshot: got %d: %s", w.Code, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=30" {
		t.Errorf("Cache-Control: got %q", cc)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type: got %q", ct)
	}
	if xt := w.Header().Get("X-Content-Type-Options"); xt != "nosniff" {
		t.Errorf("X-Content-Type-Options: got %q", xt)
	}
	var got statsSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET body is not JSON: %v", err)
	}
	want := statsSnapshot{
		GeneratedAt:     "2026-12-21T07:05:00Z",
		Window:          "24h",
		Requests24h:     702144,
		RequestsPerSec:  7.72,
		SuccessRatePct:  94.78,
		CacheHitRatePct: 46.3,
		P95LatencyMs:    302.3,
		UpPct:           99.99,
	}
	if got != want {
		t.Errorf("snapshot mismatch: got %+v want %+v", got, want)
	}
}

func TestStatsGetMalformedCacheDoesNotLeakRawValue(t *testing.T) {
	h, fc := newStatsTestHandler(t, statsTokenHash("token"))
	fc.store[statsCacheKey] = `{"secret":"internal-value"}`
	w, c := newGET("/stats")
	h.GetStats(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("malformed cache: got %d, want 503", w.Code)
	}
	if strings.Contains(w.Body.String(), "internal-value") {
		t.Error("GET leaked malformed cache content")
	}
}

func statsBadgeGET(h *Handler, metric string) *httptest.ResponseRecorder {
	w, c := newGET("/stats/badge/" + metric)
	c.Params = gin.Params{{Key: "metric", Value: metric}}
	h.GetStatsBadge(c)
	return w
}

func TestStatsBadgeKnownMetrics(t *testing.T) {
	h, fc := newStatsTestHandler(t, statsTokenHash("token"))
	fc.store[statsCacheKey] = validStatsPayload()
	cases := map[string]struct {
		label   string
		message string
	}{
		"requests24h":     {"requests / 24h", "702.1K"},
		"requestsPerSec":  {"requests/sec avg", "7.7/s"},
		"successRatePct":  {"2xx share", "94.8%"},
		"cacheHitRatePct": {"cache hit", "46.3%"},
		"p95LatencyMs":    {"p95 latency", "302ms"},
		"upPct":           {"uptime", "99.99%"},
	}
	for metric, tc := range cases {
		w := statsBadgeGET(h, metric)
		if w.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", metric, w.Code)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=30" {
			t.Errorf("%s Cache-Control: got %q", metric, cc)
		}
		var got struct {
			SchemaVersion int    `json:"schemaVersion"`
			Label         string `json:"label"`
			Message       string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Errorf("%s: not shields endpoint JSON: %v", metric, err)
			continue
		}
		if got.SchemaVersion != 1 || got.Label != tc.label || got.Message != tc.message {
			t.Errorf("%s: got %+v want label=%q message=%q", metric, got, tc.label, tc.message)
		}
	}
}

func TestStatsBadgeUnknownMetricIs404(t *testing.T) {
	h, fc := newStatsTestHandler(t, statsTokenHash("token"))
	fc.store[statsCacheKey] = validStatsPayload()
	if w := statsBadgeGET(h, "not-a-metric"); w.Code != http.StatusNotFound {
		t.Errorf("unknown metric: got %d, want 404", w.Code)
	}
}

func TestStatsBadgeMissingSnapshotIs503(t *testing.T) {
	h, _ := newStatsTestHandler(t, statsTokenHash("token"))
	if w := statsBadgeGET(h, "requests24h"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("missing snapshot badge: got %d, want 503", w.Code)
	}
}

func TestStatsBadgeMalformedCacheDoesNotLeakRawValue(t *testing.T) {
	h, fc := newStatsTestHandler(t, statsTokenHash("token"))
	fc.store[statsCacheKey] = `{"secret":"internal-value"}`
	w := statsBadgeGET(h, "requests24h")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("malformed cache badge: got %d, want 503", w.Code)
	}
	if strings.Contains(w.Body.String(), "internal-value") {
		t.Error("badge GET leaked malformed cache content")
	}
}
