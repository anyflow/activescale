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
	cluster bool
}

func New(rdb redis.Cmdable, ttl time.Duration, context string, cluster bool) *Store {
	return &Store{rdb: rdb, ttl: ttl, context: context, cluster: cluster}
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
	value, err := parseGauge(v)
	return value, err == nil, err
}

// GetGauges returns present samples by Pod identity.
func (s *Store) GetGauges(ctx context.Context, podIdentities []string, metric string) (map[string]float64, error) {
	if len(podIdentities) == 0 {
		return nil, nil
	}
	if s.cluster {
		return s.getPipelinedGauges(ctx, podIdentities, metric)
	}

	keys := make([]string, len(podIdentities))
	for i, podIdentity := range podIdentities {
		keys[i] = s.key(podIdentity, metric)
	}
	samples, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	if len(samples) != len(podIdentities) {
		return nil, fmt.Errorf("Redis MGET returned %d results for %d keys", len(samples), len(podIdentities))
	}

	values := make(map[string]float64, len(podIdentities))
	for i, sample := range samples {
		if sample == nil {
			continue
		}
		raw, ok := sample.(string)
		if !ok {
			return nil, fmt.Errorf("Redis MGET returned %T for key %q", sample, keys[i])
		}
		value, err := parseGauge(raw)
		if err != nil {
			return nil, err
		}
		values[podIdentities[i]] = value
	}
	return values, nil
}

func (s *Store) getPipelinedGauges(ctx context.Context, podIdentities []string, metric string) (map[string]float64, error) {
	commands := make([]*redis.StringCmd, len(podIdentities))
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, podIdentity := range podIdentities {
			commands[i] = pipe.Get(ctx, s.key(podIdentity, metric))
		}
		return nil
	})
	// The pipeline may report a missing key as its first error while another command fails.
	if err != nil && err != redis.Nil {
		return nil, err
	}

	values := make(map[string]float64, len(podIdentities))
	for i, command := range commands {
		raw, err := command.Result()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			return nil, err
		}
		value, err := parseGauge(raw)
		if err != nil {
			return nil, err
		}
		values[podIdentities[i]] = value
	}
	return values, nil
}

func parseGauge(raw string) (float64, error) {
	var value float64
	_, err := fmt.Sscanf(raw, "%f", &value)
	return value, err
}
