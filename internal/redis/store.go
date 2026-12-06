// internal/redis/store.go
package redisstore

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/redis/go-redis/v9"

	"activescale/internal/podmetrics"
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

// SetGauge stores a gauge and its timestamp with TTL.
func (s *Store) SetGauge(ctx context.Context, podIdentity, metric string, sample podmetrics.Sample) error {
	// Keep the number first so older adapters can still read the gauge.
	value := fmt.Sprintf("%.6f %d", sample.Value, sample.Timestamp.UnixMilli())
	return s.rdb.Set(ctx, s.key(podIdentity, metric), value, s.ttl).Err()
}

// GetGauge returns (sample, ok, err). ok=false means missing/expired.
func (s *Store) GetGauge(ctx context.Context, podIdentity, metric string) (podmetrics.Sample, bool, error) {
	v, err := s.rdb.Get(ctx, s.key(podIdentity, metric)).Result()
	if err == redis.Nil {
		return podmetrics.Sample{}, false, nil
	}
	if err != nil {
		return podmetrics.Sample{}, false, err
	}
	sample, err := parseGauge(v)
	return sample, err == nil, err
}

// GetGauges returns present samples by Pod identity.
func (s *Store) GetGauges(ctx context.Context, podIdentities []string, metric string) (map[string]podmetrics.Sample, error) {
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
	results, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	if len(results) != len(podIdentities) {
		return nil, fmt.Errorf("Redis MGET returned %d results for %d keys", len(results), len(podIdentities))
	}

	samples := make(map[string]podmetrics.Sample, len(podIdentities))
	for i, result := range results {
		if result == nil {
			continue
		}
		raw, ok := result.(string)
		if !ok {
			return nil, fmt.Errorf("Redis MGET returned %T for key %q", result, keys[i])
		}
		sample, err := parseGauge(raw)
		if err != nil {
			return nil, err
		}
		samples[podIdentities[i]] = sample
	}
	return samples, nil
}

func (s *Store) getPipelinedGauges(ctx context.Context, podIdentities []string, metric string) (map[string]podmetrics.Sample, error) {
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

	samples := make(map[string]podmetrics.Sample, len(podIdentities))
	for i, command := range commands {
		raw, err := command.Result()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			return nil, err
		}
		sample, err := parseGauge(raw)
		if err != nil {
			return nil, err
		}
		samples[podIdentities[i]] = sample
	}
	return samples, nil
}

func parseGauge(raw string) (podmetrics.Sample, error) {
	var sample podmetrics.Sample
	var timestampMillis int64
	fields, err := fmt.Sscanf(raw, "%f %d", &sample.Value, &timestampMillis)
	if fields == 1 && err == io.EOF {
		// Legacy values contain only the gauge.
		return sample, nil
	}
	if err != nil {
		return podmetrics.Sample{}, err
	}
	sample.Timestamp = time.UnixMilli(timestampMillis).UTC()
	return sample, nil
}
