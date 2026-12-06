package main

import (
	"context"
	"net"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	metricsv3 "github.com/envoyproxy/go-control-plane/envoy/service/metrics/v3"
	dto "github.com/prometheus/client_model/go"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"activescale/internal/envoy"
	"activescale/internal/podmetrics"
	redisstore "activescale/internal/redis"
)

func TestDurationWithMinimum(t *testing.T) {
	settings := []struct {
		name     string
		minimum  time.Duration
		fallback time.Duration
	}{
		{"METRIC_TTL/--ttl", minimumMetricTTL, defaultMetricTTL},
		{"LOG_METRICS_SUMMARY_INTERVAL", minimumSummaryInterval, defaultSummaryInterval},
	}
	for _, setting := range settings {
		t.Run(setting.name, func(t *testing.T) {
			tests := []struct {
				name  string
				value time.Duration
				want  time.Duration
			}{
				{"negative", -time.Second, setting.fallback},
				{"zero", 0, setting.fallback},
				{"below minimum", setting.minimum - time.Millisecond, setting.fallback},
				{"minimum", setting.minimum, setting.minimum},
				{"above minimum", setting.minimum + time.Second, setting.minimum + time.Second},
				{"default", setting.fallback, setting.fallback},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					if got := durationWithMinimum(setting.name, tt.value, setting.minimum, setting.fallback); got != tt.want {
						t.Errorf("durationWithMinimum(%s, %s) = %s, want %s", setting.name, tt.value, got, tt.want)
					}
				})
			}
		})
	}
}

func TestMetricsStreamResumesAfterConnectionAge(t *testing.T) {
	const ttl = 20 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), ttl)
	defer cancel()

	writes := make(chan metricWrite, 2)
	store := redisstore.New(&recordingRedis{writes: writes}, ttl, "test", false)
	server := newMetricsGRPCServer(1<<20, time.Second, 250*time.Millisecond)
	envoy.NewMetricsServer(store, time.Hour).Register(server)
	listener := bufconn.Listen(1 << 20)
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	go func() { _ = server.Serve(listener) }()

	conn, err := grpc.NewClient("passthrough:///metrics", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := metricsv3.NewMetricsServiceClient(conn)

	openAndSend := func(value float64, timestampMillis int64, storedValue string) metricsv3.MetricsService_StreamMetricsClient {
		t.Helper()
		stream, err := client.StreamMetrics(ctx, grpc.WaitForReady(true))
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&metricsv3.StreamMetricsMessage{
			Identifier: &metricsv3.StreamMetricsMessage_Identifier{
				Node: &corev3.Node{Id: "sidecar~127.0.0.1~app.default~default.svc.cluster.local"},
			},
			EnvoyMetrics: []*dto.MetricFamily{{
				Name: proto.String("http.inbound_0.0.0.0_8080.downstream_rq_active"),
				Metric: []*dto.Metric{{
					Gauge:       &dto.Gauge{Value: proto.Float64(value)},
					TimestampMs: proto.Int64(timestampMillis),
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		want := metricWrite{"test:app.default:" + podmetrics.InboundActiveRequests, storedValue, ttl}
		select {
		case got := <-writes:
			if got != want {
				t.Fatalf("write = %#v, want %#v", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("metric was not written: %v", ctx.Err())
		}
		return stream
	}

	first := openAndSend(1, 1796518800123, "1.000000 1796518800123")
	if err := first.RecvMsg(new(metricsv3.StreamMetricsResponse)); status.Code(err) != codes.Unavailable {
		t.Fatalf("active stream returned %v, want Unavailable after connection expiry", err)
	}
	openAndSend(2, 1796518801123, "2.000000 1796518801123")
}

type metricWrite struct {
	key        string
	value      any
	expiration time.Duration
}

type recordingRedis struct {
	redis.Cmdable
	writes chan<- metricWrite
}

func (r *recordingRedis) Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx)
	select {
	case r.writes <- metricWrite{key, value, expiration}:
		cmd.SetVal("OK")
	case <-ctx.Done():
		cmd.SetErr(ctx.Err())
	}
	return cmd
}
