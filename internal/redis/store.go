// internal/redis/store.go
package redisstore

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

type Store struct {
	// Cmdable is implemented by *redis.Client and *redis.ClusterClient.
	rdb     redis.Cmdable
	ttl     time.Duration
	context string
}

func New(rdb redis.Cmdable, ttl time.Duration, context string) *Store {
	return &Store{rdb: rdb, ttl: ttl, context: context}
}

func (s *Store) key(podIdentity, metric string) string {
	return fmt.Sprintf("%s:%s:%s", s.context, podIdentity, metric)
}

// SetGauge stores a single gauge value with TTL.
func (s *Store) SetGauge(ctx context.Context, podIdentity, metric string, val float64) error {
	return s.rdb.Set(ctx, s.key(podIdentity, metric), fmt.Sprintf("%.6f", val), s.ttl).Err()
}

// GetGauge returns (value, ok, err). ok=false means missing/expired.
func (s *Store) GetGauge(ctx context.Context, podIdentity, metric string) (float64, bool, error) {
	v, err := s.rdb.Get(ctx, s.key(podIdentity, metric)).Result()
	if err == redis.Nil {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var f float64
	_, scanErr := fmt.Sscanf(v, "%f", &f)
	if scanErr != nil {
		return 0, false, scanErr
	}
	return f, true, nil
}
