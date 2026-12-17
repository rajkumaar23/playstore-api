package config

import (
	"testing"
	"time"
)

func TestLoadEnvDefaults(t *testing.T) {
	cfg := LoadEnv()
	if cfg.CacheTTL != 24*time.Hour {
		t.Errorf("CacheTTL default: got %s want 24h", cfg.CacheTTL)
	}
	if cfg.NegativeCacheTTL != 15*time.Minute {
		t.Errorf("NegativeCacheTTL default: got %s want 15m", cfg.NegativeCacheTTL)
	}
	if !cfg.RateLimitEnabled {
		t.Error("RateLimitEnabled default: got false want true")
	}
	if cfg.RateLimitGlobalRPS != 12 || cfg.RateLimitGlobalBurst != 20 {
		t.Errorf("global rate limit default: got %d/%d want 12/20",
			cfg.RateLimitGlobalRPS, cfg.RateLimitGlobalBurst)
	}
	if cfg.RateLimitIPRPS != 1 || cfg.RateLimitIPBurst != 5 {
		t.Errorf("per-IP rate limit default: got %d/%d want 1/5",
			cfg.RateLimitIPRPS, cfg.RateLimitIPBurst)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("CACHE_TTL", "48h")
	t.Setenv("NEGATIVE_CACHE_TTL", "10m")
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_GLOBAL_RPS", "30")
	t.Setenv("RATE_LIMIT_GLOBAL_BURST", "60")
	t.Setenv("RATE_LIMIT_IP_RPS", "2")
	t.Setenv("RATE_LIMIT_IP_BURST", "10")

	cfg := LoadEnv()
	if cfg.CacheTTL != 48*time.Hour {
		t.Errorf("CACHE_TTL: got %s want 48h", cfg.CacheTTL)
	}
	if cfg.NegativeCacheTTL != 10*time.Minute {
		t.Errorf("NEGATIVE_CACHE_TTL: got %s want 10m", cfg.NegativeCacheTTL)
	}
	if cfg.RateLimitEnabled {
		t.Error("RATE_LIMIT_ENABLED=false: got true")
	}
	if cfg.RateLimitGlobalRPS != 30 || cfg.RateLimitGlobalBurst != 60 {
		t.Errorf("global: got %d/%d want 30/60", cfg.RateLimitGlobalRPS, cfg.RateLimitGlobalBurst)
	}
	if cfg.RateLimitIPRPS != 2 || cfg.RateLimitIPBurst != 10 {
		t.Errorf("per-IP: got %d/%d want 2/10", cfg.RateLimitIPRPS, cfg.RateLimitIPBurst)
	}
}

func TestLoadEnvInvalidValuesFallBack(t *testing.T) {
	t.Setenv("CACHE_TTL", "abc")
	t.Setenv("NEGATIVE_CACHE_TTL", "xyz")
	t.Setenv("RATE_LIMIT_ENABLED", "maybe")
	t.Setenv("RATE_LIMIT_GLOBAL_RPS", "lots")
	t.Setenv("RATE_LIMIT_GLOBAL_BURST", "-5")
	t.Setenv("RATE_LIMIT_IP_RPS", "0")

	cfg := LoadEnv()
	if cfg.CacheTTL != 24*time.Hour {
		t.Errorf("invalid CACHE_TTL: got %s want 24h fallback", cfg.CacheTTL)
	}
	if cfg.NegativeCacheTTL != 15*time.Minute {
		t.Errorf("invalid NEGATIVE_CACHE_TTL: got %s want 15m fallback", cfg.NegativeCacheTTL)
	}
	if !cfg.RateLimitEnabled {
		t.Error("invalid RATE_LIMIT_ENABLED: expected true fallback")
	}
	if cfg.RateLimitGlobalRPS != 12 || cfg.RateLimitGlobalBurst != 20 {
		t.Errorf("invalid global values: got %d/%d want 12/20 fallback",
			cfg.RateLimitGlobalRPS, cfg.RateLimitGlobalBurst)
	}
	if cfg.RateLimitIPRPS != 1 {
		t.Errorf("zero RATE_LIMIT_IP_RPS: got %d want 1 fallback", cfg.RateLimitIPRPS)
	}
}
