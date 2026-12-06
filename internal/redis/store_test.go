package redisstore

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"activescale/internal/podmetrics"
)

func TestKeyPreservesPodIdentity(t *testing.T) {
	t.Parallel()
	store := Store{context: "activescale:cluster-02"}
	const want = "activescale:cluster-02:api.v2.default:inbound_active_requests"
	if got := store.key("api.v2.default", "inbound_active_requests"); got != want {
		t.Errorf("Redis key = %q, want %q", got, want)
	}
}

func TestGetGauges(t *testing.T) {
	t.Parallel()

	pods := []string{"gone.default", "idle.default", "busy.default"}
	wantKeys := []string{"metrics:gone.default:requests", "metrics:idle.default:requests", "metrics:busy.default:requests"}
	wantValues := map[string]podmetrics.Sample{
		"idle.default": {Value: 0, Timestamp: time.UnixMilli(1796518800123).UTC()},
		"busy.default": {Value: 3.5},
	}
	for _, mode := range []struct {
		name    string
		cluster bool
	}{{"standalone", false}, {"cluster", true}} {
		t.Run(mode.name, func(t *testing.T) {
			client := &batchClient{samples: []any{nil, "0 1796518800123", "3.5"}}
			store := New(client, time.Second, "metrics", mode.cluster)
			values, err := store.GetGauges(t.Context(), pods, "requests")
			if err != nil || !reflect.DeepEqual(values, wantValues) {
				t.Fatalf("GetGauges() = %v, %v; want %v, nil", values, err, wantValues)
			}
			if !reflect.DeepEqual(client.keys, wantKeys) {
				t.Errorf("keys = %v, want %v", client.keys, wantKeys)
			}
			wantMethod := "MGET"
			if mode.cluster {
				wantMethod = "pipeline"
			}
			if !reflect.DeepEqual(client.calls, []string{wantMethod}) {
				t.Errorf("Redis calls = %v, want one %s", client.calls, wantMethod)
			}
		})
	}
}

func TestParseGaugeRejectsInvalidTimestamp(t *testing.T) {
	t.Parallel()

	if _, err := parseGauge("3.5 invalid"); err == nil {
		t.Fatal("parseGauge accepted an invalid timestamp")
	}
}

func TestGetGaugesReturnsRedisErrors(t *testing.T) {
	t.Parallel()

	failure := errors.New("Redis is unavailable")
	pods := []string{"gone.default", "busy.default"}
	t.Run("standalone command failure", func(t *testing.T) {
		store := New(&batchClient{mgetErr: failure}, time.Second, "metrics", false)
		if values, err := store.GetGauges(t.Context(), pods, "requests"); values != nil || !errors.Is(err, failure) {
			t.Fatalf("GetGauges() = %v, %v; want nil, %v", values, err, failure)
		}
	})
	t.Run("cluster command failure after missing key", func(t *testing.T) {
		client := &batchClient{samples: []any{nil, failure}}
		store := New(client, time.Second, "metrics", true)
		if values, err := store.GetGauges(t.Context(), pods, "requests"); values != nil || !errors.Is(err, failure) {
			t.Fatalf("GetGauges() = %v, %v; want nil, %v", values, err, failure)
		}
	})
}

func TestGetGaugesSkipsEmptyBatch(t *testing.T) {
	t.Parallel()

	// A nil client fails the test if GetGauges issues a Redis command.
	store := New(nil, time.Second, "metrics", false)
	if values, err := store.GetGauges(t.Context(), nil, "requests"); len(values) != 0 || err != nil {
		t.Fatalf("GetGauges() = %v, %v; want no values or error", values, err)
	}
}

type batchClient struct {
	redis.Cmdable
	samples []any
	mgetErr error
	calls   []string
	keys    []string
}

func (c *batchClient) MGet(_ context.Context, keys ...string) *redis.SliceCmd {
	c.calls = append(c.calls, "MGET")
	c.keys = append(c.keys, keys...)
	return redis.NewSliceResult(c.samples, c.mgetErr)
}

func (c *batchClient) Pipelined(_ context.Context, fn func(redis.Pipeliner) error) ([]redis.Cmder, error) {
	c.calls = append(c.calls, "pipeline")
	pipe := &batchPipeline{client: c}
	if err := fn(pipe); err != nil {
		return nil, err
	}
	for _, cmd := range pipe.commands {
		if err := cmd.Err(); err != nil {
			return pipe.commands, err
		}
	}
	return pipe.commands, nil
}

type batchPipeline struct {
	redis.Pipeliner
	client   *batchClient
	commands []redis.Cmder
}

func (p *batchPipeline) Get(_ context.Context, key string) *redis.StringCmd {
	sample := p.client.samples[len(p.commands)]
	p.client.keys = append(p.client.keys, key)
	var cmd *redis.StringCmd
	switch value := sample.(type) {
	case string:
		cmd = redis.NewStringResult(value, nil)
	case error:
		cmd = redis.NewStringResult("", value)
	default:
		cmd = redis.NewStringResult("", redis.Nil)
	}
	p.commands = append(p.commands, cmd)
	return cmd
}
