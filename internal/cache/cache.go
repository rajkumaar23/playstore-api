package cache

import (
	"context"
	"time"
)

type Cache interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	// Raw variants bypass the cache hit/miss counters so internal bookkeeping
	// reads do not distort the public cache-hit-rate metric.
	GetRaw(ctx context.Context, key string) (string, error)
	SetRaw(ctx context.Context, key, value string, ttl time.Duration) error
	Close() error
}
