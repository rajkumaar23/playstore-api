package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"playstore-api/internal/config"

	"github.com/gin-gonic/gin"
)

const (
	statsMaxBodyBytes = 4096
	statsCacheMaxAge  = "30"
	statsCacheKey     = "playstore:stats:v1"
)

// statsSnapshot is the fixed public aggregate shape served by GET /stats.
// Only whitelisted aggregates leave the LAN; no metric labels, request
// identifiers, package IDs, or client fields are part of this schema.
type statsSnapshot struct {
	GeneratedAt     string  `json:"generatedAt"`
	Window          string  `json:"window"`
	Requests24h     int64   `json:"requests24h"`
	RequestsPerSec  float64 `json:"requestsPerSec"`
	SuccessRatePct  float64 `json:"successRatePct"`
	CacheHitRatePct float64 `json:"cacheHitRatePct"`
	P95LatencyMs    float64 `json:"p95LatencyMs"`
	UpPct           float64 `json:"upPct"`
}

// statsStore owns the ingest token hash and validates the fixed snapshot.
// The snapshot itself lives in the existing Redis cache under statsCacheKey;
// the plaintext token never lands on this box: the operator exports only
// STATS_TOKEN_HASH (SHA-256 hex) while the producer holds the token.
type statsStore struct {
	tokenHash []byte
}

func newStatsStore(cfg *config.Config) *statsStore {
	raw := strings.TrimSpace(cfg.StatsTokenHash)
	var hash []byte
	if raw == "" {
		log.Printf("stats ingest disabled: STATS_TOKEN_HASH is not set")
	} else {
		decoded, err := hex.DecodeString(raw)
		if err != nil || len(decoded) != sha256.Size {
			log.Printf("stats ingest disabled: STATS_TOKEN_HASH must be %d hex characters", sha256.Size*2)
		} else {
			hash = decoded
		}
	}
	return &statsStore{tokenHash: hash}
}

func (s *statsStore) authorized(header string) bool {
	if len(s.tokenHash) == 0 {
		return false
	}
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return false
	}
	token := strings.TrimSpace(header[len(prefix):])
	if token == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], s.tokenHash) == 1
}

func finiteInRange(v float64, lo, hi float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= lo && v <= hi
}

func validateStatsSnapshot(s statsSnapshot) error {
	if s.Window != "24h" {
		return errors.New("window must be 24h")
	}
	if _, err := time.Parse(time.RFC3339, s.GeneratedAt); err != nil {
		return errors.New("generatedAt must be RFC3339")
	}
	if s.Requests24h < 0 || s.Requests24h > 1_000_000_000 {
		return errors.New("requests24h out of range")
	}
	if !finiteInRange(s.RequestsPerSec, 0, 1_000_000) {
		return errors.New("requestsPerSec out of range")
	}
	if !finiteInRange(s.SuccessRatePct, 0, 100) {
		return errors.New("successRatePct out of range")
	}
	if !finiteInRange(s.CacheHitRatePct, 0, 100) {
		return errors.New("cacheHitRatePct out of range")
	}
	if !finiteInRange(s.P95LatencyMs, 0, 100_000) {
		return errors.New("p95LatencyMs out of range")
	}
	if !finiteInRange(s.UpPct, 0, 100) {
		return errors.New("upPct out of range")
	}
	return nil
}

func parseStatsSnapshot(raw string) (statsSnapshot, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var snap statsSnapshot
	if err := dec.Decode(&snap); err != nil {
		return statsSnapshot{}, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return statsSnapshot{}, errors.New("trailing data after stats snapshot")
	}
	if err := validateStatsSnapshot(snap); err != nil {
		return statsSnapshot{}, err
	}
	return snap, nil
}

var statsBadgeLabels = map[string]string{
	"requests24h":     "requests / 24h",
	"requestsPerSec":  "requests/sec avg",
	"successRatePct":  "2xx share",
	"cacheHitRatePct": "cache hit",
	"p95LatencyMs":    "p95 latency",
	"upPct":           "uptime",
}

func compactCount(n int64) string {
	v := float64(n)
	switch {
	case v >= 1e9:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1e9), ".0") + "B"
	case v >= 1e6:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1e6), ".0") + "M"
	case v >= 1e3:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1e3), ".0") + "K"
	default:
		return fmt.Sprintf("%d", n)
	}
}

func statsBadgeMessage(metric string, s statsSnapshot) string {
	switch metric {
	case "requests24h":
		return compactCount(s.Requests24h)
	case "requestsPerSec":
		return fmt.Sprintf("%.1f/s", s.RequestsPerSec)
	case "successRatePct":
		return fmt.Sprintf("%.1f%%", s.SuccessRatePct)
	case "cacheHitRatePct":
		return fmt.Sprintf("%.1f%%", s.CacheHitRatePct)
	case "p95LatencyMs":
		if s.P95LatencyMs >= 1000 {
			return fmt.Sprintf("%.2fs", s.P95LatencyMs/1000)
		}
		return fmt.Sprintf("%.0fms", s.P95LatencyMs)
	case "upPct":
		return fmt.Sprintf("%.2f%%", s.UpPct)
	default:
		return ""
	}
}

func (h *Handler) GetStatsBadge(c *gin.Context) {
	metric := c.Params.ByName("metric")
	label, ok := statsBadgeLabels[metric]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "unknown stats metric"})
		return
	}
	raw, err := h.Cache.GetRaw(c.Request.Context(), statsCacheKey)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stats unavailable"})
		return
	}
	snap, err := parseStatsSnapshot(raw)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stats unavailable"})
		return
	}
	c.Header("Cache-Control", "public, max-age="+statsCacheMaxAge)
	c.Header("X-Content-Type-Options", "nosniff")
	c.JSON(http.StatusOK, gin.H{
		"schemaVersion": 1,
		"label":         label,
		"message":       statsBadgeMessage(metric, snap),
	})
}

func (h *Handler) GetStats(c *gin.Context) {
	raw, err := h.Cache.GetRaw(c.Request.Context(), statsCacheKey)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stats unavailable"})
		return
	}
	snap, err := parseStatsSnapshot(raw)
	if err != nil {
		// Treat a malformed cache value as unavailable rather than leaking it.
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stats unavailable"})
		return
	}
	data, err := json.Marshal(snap)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stats unavailable"})
		return
	}
	c.Header("Cache-Control", "public, max-age="+statsCacheMaxAge)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "application/json; charset=utf-8", data)
}

func (h *Handler) PostStats(c *gin.Context) {
	if !h.stats.authorized(c.Request.Header.Get("Authorization")) {
		c.Header("WWW-Authenticate", `Bearer realm="playstore-stats"`)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, statsMaxBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	var snap statsSnapshot
	if err := dec.Decode(&snap); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid stats payload"})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid stats payload"})
		return
	}
	if err := validateStatsSnapshot(snap); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid stats payload"})
		return
	}
	data, err := json.Marshal(snap)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store stats"})
		return
	}
	if err := h.Cache.SetRaw(c.Request.Context(), statsCacheKey, string(data), 0); err != nil {
		log.Printf("failed to store stats snapshot: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store stats"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
