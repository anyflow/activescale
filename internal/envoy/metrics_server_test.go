package envoy

import (
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"activescale/internal/podmetrics"
)

func TestExtractPodIdentity(t *testing.T) {
	t.Parallel()

	const nodeID = "sidecar~10.0.0.1~api.v2.default~routing.example"
	tests := []struct {
		name string
		node *corev3.Node
		want string
	}{
		{
			name: "prefer metadata over node ID",
			node: &corev3.Node{
				Id: nodeID,
				Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
					"NAME":      structpb.NewStringValue(" api.v2 "),
					"NAMESPACE": structpb.NewStringValue(" other "),
				}},
			},
			want: "api.v2.other",
		},
		{
			name: "preserve the full Pod identity from the node ID",
			node: &corev3.Node{Id: nodeID},
			want: "api.v2.default",
		},
		{
			name: "fall back with incomplete metadata",
			node: &corev3.Node{
				Id: nodeID,
				Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
					"NAME": structpb.NewStringValue("incomplete"),
				}},
			},
			want: "api.v2.default",
		},
		{name: "missing node"},
		{name: "opaque node ID", node: &corev3.Node{Id: "api.v2.default"}},
		{name: "identity without namespace", node: &corev3.Node{Id: "sidecar~10.0.0.1~api.~routing.example"}},
		{name: "Redis key separator in identity", node: &corev3.Node{Id: "sidecar~10.0.0.1~api:v2.default~routing.example"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := extractPodIdentity(test.node); got != test.want {
				t.Errorf("Pod identity = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCollectMetricValues(t *testing.T) {
	t.Parallel()

	oldest := time.UnixMilli(1796518800123)
	newer := oldest.Add(time.Second)
	receivedAt := newer.Add(time.Second)
	metricFamilies := []*dto.MetricFamily{
		{
			Name: proto.String("http.inbound_0.0.0.0_8080;.downstream_rq_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(2)}, TimestampMs: proto.Int64(newer.UnixMilli())},
				{Gauge: &dto.Gauge{Value: proto.Float64(3)}, TimestampMs: proto.Int64(oldest.UnixMilli())},
			},
		},
		{
			Name: proto.String("http.outbound_0.0.0.0_8443;.downstream_rq_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(4)}},
			},
		},
		{
			Name: proto.String("listener.0.0.0.0_8443.downstream_cx_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(7)}, TimestampMs: proto.Int64(newer.UnixMilli())},
			},
		},
		{
			Name: proto.String("listener.0.0.0.0_8080.downstream_cx_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(5)}},
			},
		},
		{
			Name: proto.String("listener.0.0.0.0_8443.worker_0.downstream_cx_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(13)}},
			},
		},
		{
			Name: proto.String("listener.admin.main_thread.downstream_cx_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(9)}},
			},
		},
	}

	values, droppedByName := collectMetricValues(metricFamilies, receivedAt)
	want := map[string]podmetrics.Sample{
		podmetrics.InboundActiveRequests:  {Value: 5, Timestamp: oldest},
		podmetrics.OutboundActiveRequests: {Value: 4, Timestamp: receivedAt},
		podmetrics.ActiveConnections:      {Value: 12, Timestamp: newer},
	}
	for name, expected := range want {
		if sample := values[name]; sample.Value != expected.Value || !sample.Timestamp.Equal(expected.Timestamp) {
			t.Errorf("%s sample = %v, want %v", name, sample, expected)
		}
	}
	if droppedByName != 2 {
		t.Fatalf("droppedByName = %d, want 2", droppedByName)
	}
}

func TestCollectMetricValuesRequiresAnObservedGauge(t *testing.T) {
	t.Parallel()

	const envoyName = "http.inbound_0.0.0.0_8080;.downstream_rq_active"
	gauge := &dto.MetricFamily{
		Name:   proto.String(envoyName),
		Metric: []*dto.Metric{{Gauge: &dto.Gauge{}}},
	}

	receivedAt := time.Now()
	values, _ := collectMetricValues([]*dto.MetricFamily{gauge}, receivedAt)
	if _, ok := values[podmetrics.InboundActiveRequests]; ok {
		t.Fatalf("gauge without a value was observed: values=%v", values)
	}

	gauge.Metric[0].Gauge.Value = proto.Float64(0)
	values, _ = collectMetricValues([]*dto.MetricFamily{gauge}, receivedAt)
	sample, found := values[podmetrics.InboundActiveRequests]
	if !found || sample.Value != 0 || !sample.Timestamp.Equal(receivedAt) {
		t.Fatalf("explicit zero was not observed: values=%v", values)
	}
}
