package api

import (
	"net/http"
	"playstore-api/internal/config"
	"playstore-api/internal/scraper"
	"strings"
	"testing"
	"time"
)

// The landing page is served by the same binary that enforces the limits,
// so it must state the instance's actual configured values — not the code
// defaults, and not another instance's values.
func TestLandingPageRendersConfiguredRateLimits(t *testing.T) {
	h := NewHandler(scraper.NewPlaystoreScraper(), newFakeCache(), &config.Config{
		DefaultGeoLocation:   "US",
		CacheTTL:             24 * time.Hour,
		RateLimitEnabled:     true,
		RateLimitGlobalRPS:   33,
		RateLimitGlobalBurst: 99,
		RateLimitIPRPS:       7,
		RateLimitIPBurst:     42,
	})
	w, c := newGET("/")
	h.GetREADME(c)
	if w.Code != http.StatusOK {
		t.Fatalf("landing page: got %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"bounded to <code>7</code> request/sec per IP (burst <code>42</code>)",
		"shared budget of <code>33</code>/sec",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing page missing configured value in %q", want)
		}
	}
}

func TestLandingPageStatesWhenRateLimitingDisabled(t *testing.T) {
	h := NewHandler(scraper.NewPlaystoreScraper(), newFakeCache(), &config.Config{
		DefaultGeoLocation: "US",
		CacheTTL:           24 * time.Hour,
		RateLimitEnabled:   false,
	})
	w, c := newGET("/")
	h.GetREADME(c)
	body := w.Body.String()
	if !strings.Contains(body, "Rate limiting is disabled on this instance") {
		t.Error("disabled instance: landing page does not say so")
	}
	if strings.Contains(body, "bounded to <code>1</code> request/sec per IP") {
		t.Error("disabled instance: landing page still quotes the enabled limits")
	}
}

// The stats ribbon is fed by the fixed aggregate snapshot only. The page must
// fetch the local /stats endpoint and never embed Grafana/Prometheus details.
func TestLandingPageIncludesPublicStatsHook(t *testing.T) {
	h := NewHandler(scraper.NewPlaystoreScraper(), newFakeCache(), &config.Config{
		DefaultGeoLocation: "US",
		CacheTTL:           24 * time.Hour,
	})
	w, c := newGET("/")
	h.GetREADME(c)
	body := w.Body.String()
	for _, want := range []string{
		`id="heroStats"`,
		`id="hsReq"`,
		`id="hsRps"`,
		`id="hsOk"`,
		`id="hsCache"`,
		`id="hsP95"`,
		`id="hsUp"`,
		`BASE + "/stats"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing page missing stats hook %q", want)
		}
	}
}
