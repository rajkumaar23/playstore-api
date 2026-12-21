package config

import (
	"log"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

const (
	defaultCacheTTL             = 24 * time.Hour
	defaultNegativeCacheTTL     = 15 * time.Minute
	defaultRateLimitEnabled     = true
	defaultRateLimitGlobalRPS   = 12
	defaultRateLimitGlobalBurst = 20
	defaultRateLimitIPRPS       = 1
	defaultRateLimitIPBurst     = 5
)

type Config struct {
	RedisAddress         string
	ServerPort           string
	MetricsPort          string
	GinMode              string
	DefaultGeoLocation   string
	CacheTTL             time.Duration
	NegativeCacheTTL     time.Duration
	RateLimitEnabled     bool
	RateLimitGlobalRPS   int
	RateLimitGlobalBurst int
	RateLimitIPRPS       int
	RateLimitIPBurst     int
	StatsTokenHash       string
}

// envDuration reads a Go duration string from the environment, falling back
// to def on absence or a parse error.
func envDuration(name string, def time.Duration) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		log.Printf("invalid %s %q, falling back to %s: %v", name, raw, def, err)
		return def
	}
	return parsed
}

// envInt reads a positive integer from the environment, falling back to def
// on absence, a parse error, or a non-positive value.
func envInt(name string, def int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		log.Printf("invalid %s %q, falling back to %d", name, raw, def)
		return def
	}
	return parsed
}

// envBool reads a boolean from the environment, falling back to def on
// absence or a parse error.
func envBool(name string, def bool) bool {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		log.Printf("invalid %s %q, falling back to %t", name, raw, def)
		return def
	}
	return parsed
}

func LoadEnv() *Config {
	_ = godotenv.Load()

	serverPort := os.Getenv("SERVER_PORT")
	if serverPort == "" {
		serverPort = "5003"
	}

	metricsPort := os.Getenv("METRICS_PORT")
	if metricsPort == "" {
		metricsPort = "5004"
	}

	defaultGL := os.Getenv("DEFAULT_GL")
	if defaultGL == "" {
		defaultGL = "US"
	}

	return &Config{
		GinMode:              os.Getenv("GIN_MODE"),
		RedisAddress:         os.Getenv("REDIS_ADDRESS"),
		ServerPort:           serverPort,
		MetricsPort:          metricsPort,
		DefaultGeoLocation:   defaultGL,
		CacheTTL:             envDuration("CACHE_TTL", defaultCacheTTL),
		NegativeCacheTTL:     envDuration("NEGATIVE_CACHE_TTL", defaultNegativeCacheTTL),
		RateLimitEnabled:     envBool("RATE_LIMIT_ENABLED", defaultRateLimitEnabled),
		RateLimitGlobalRPS:   envInt("RATE_LIMIT_GLOBAL_RPS", defaultRateLimitGlobalRPS),
		RateLimitGlobalBurst: envInt("RATE_LIMIT_GLOBAL_BURST", defaultRateLimitGlobalBurst),
		RateLimitIPRPS:       envInt("RATE_LIMIT_IP_RPS", defaultRateLimitIPRPS),
		RateLimitIPBurst:     envInt("RATE_LIMIT_IP_BURST", defaultRateLimitIPBurst),
		StatsTokenHash:       os.Getenv("STATS_TOKEN_HASH"),
	}
}
