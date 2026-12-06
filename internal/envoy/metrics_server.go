// internal/envoy/metrics_server.go
package envoy

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	metricsv3 "github.com/envoyproxy/go-control-plane/envoy/service/metrics/v3"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"

	"activescale/internal/podmetrics"
	redisstore "activescale/internal/redis"
)

type MetricsServer struct {
	metricsv3.UnimplementedMetricsServiceServer
	store *redisstore.Store

	logOnce       sync.Once
	logEvery      time.Duration
	recvMessages  uint64
	dropByID      uint64
	dropName      uint64
	storedMetrics uint64
}

func NewMetricsServer(store *redisstore.Store, logEvery time.Duration) *MetricsServer {
	return &MetricsServer{
		store:    store,
		logEvery: logEvery,
	}
}

func (s *MetricsServer) Register(grpcServer *grpc.Server) {
	metricsv3.RegisterMetricsServiceServer(grpcServer, s)
}

func (s *MetricsServer) StreamMetrics(stream metricsv3.MetricsService_StreamMetricsServer) error {
	ctx := stream.Context()
	s.logOnce.Do(func() {
		go s.logSummary()
	})

	var podIdentity string
	missingLogged := false
	for {
		msg, err := stream.Recv()
		if err != nil {
			if status.Code(err) == codes.Canceled {
				klog.V(4).Infof("metrics stream ended: %v", err)
			} else {
				klog.Warningf("metrics stream recv error: %v", err)
			}
			return err
		}
		receivedAt := time.Now()
		atomic.AddUint64(&s.recvMessages, 1)

		if podIdentity == "" {
			podIdentity = extractPodIdentity(msg.GetIdentifier().GetNode())
		}
		if podIdentity == "" {
			if !missingLogged {
				klog.V(4).Info("missing pod identity in metrics stream")
				missingLogged = true
			}
			atomic.AddUint64(&s.dropByID, 1)
			continue
		}
		samples, droppedByName := collectMetricValues(msg.GetEnvoyMetrics(), receivedAt)
		if droppedByName > 0 {
			atomic.AddUint64(&s.dropName, uint64(droppedByName))
		}

		for _, metricName := range podmetrics.Names() {
			sample, found := samples[metricName]
			if !found {
				continue
			}
			if err := s.store.SetGauge(ctx, podIdentity, metricName, sample); err != nil {
				klog.Warningf("redis set failed pod_identity=%s: %v", podIdentity, err)
			} else {
				atomic.AddUint64(&s.storedMetrics, 1)
				klog.V(4).Infof("stored %s pod_identity=%s value=%.6f", metricName, podIdentity, sample.Value)
			}
		}
	}
}

func collectMetricValues(metricFamilies []*dto.MetricFamily, receivedAt time.Time) (map[string]podmetrics.Sample, int) {
	totals := make(map[string]podmetrics.Sample, len(podmetrics.Names()))
	droppedByName := 0

	for _, metricFamily := range metricFamilies {
		name := metricFamily.GetName()
		if name == "" {
			klog.V(4).Info("missing metric family name")
			continue
		}

		metricName, ok := podmetrics.MatchMetricName(name)
		if !ok {
			klog.V(4).Infof("skipping metric name=%s", name)
			droppedByName++
			continue
		}

		for _, metric := range metricFamily.GetMetric() {
			if gauge := metric.GetGauge(); gauge != nil && gauge.Value != nil {
				timestamp := receivedAt
				if timestampMillis := metric.GetTimestampMs(); timestampMillis > 0 {
					timestamp = time.UnixMilli(timestampMillis)
				}
				total := totals[metricName]
				total.Value += gauge.GetValue()
				// An aggregate is only as fresh as its oldest contributing sample.
				if total.Timestamp.IsZero() || timestamp.Before(total.Timestamp) {
					total.Timestamp = timestamp
				}
				totals[metricName] = total
			}
		}
	}

	return totals, droppedByName
}

func (s *MetricsServer) logSummary() {
	ticker := time.NewTicker(s.logEvery)
	defer ticker.Stop()

	for range ticker.C {
		messages := atomic.SwapUint64(&s.recvMessages, 0)
		dropByID := atomic.SwapUint64(&s.dropByID, 0)
		dropName := atomic.SwapUint64(&s.dropName, 0)
		stored := atomic.SwapUint64(&s.storedMetrics, 0)
		klog.Infof("envoy metrics summary in last %s: messages=%d stored_metrics=%d dropped_by_ids=%d dropped_by_names=%d",
			s.logEvery, messages, stored, dropByID, dropName)
	}
}

func extractPodIdentity(node *corev3.Node) string {
	fields := node.GetMetadata().GetFields()
	podName := strings.TrimSpace(fields["NAME"].GetStringValue())
	namespace := strings.TrimSpace(fields["NAMESPACE"].GetStringValue())
	if podName != "" && namespace != "" {
		return podmetrics.PodIdentity(podName, namespace)
	}

	// The third node ID field contains the full Pod identity before the DNS domain.
	parts := strings.SplitN(node.GetId(), "~", 4)
	if len(parts) != 4 || parts[3] == "" {
		return ""
	}

	podIdentity := parts[2]
	if strings.IndexByte(podIdentity, '.') < 1 || strings.HasSuffix(podIdentity, ".") || strings.ContainsRune(podIdentity, ':') {
		return ""
	}
	return podIdentity
}
