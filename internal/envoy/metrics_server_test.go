package envoy

import (
	"testing"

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

	metricFamilies := []*dto.MetricFamily{
		{
			Name: proto.String("http.inbound_0.0.0.0_8080;.downstream_rq_active"),
			Metric: []*dto.Metric{
				{Gauge: &dto.Gauge{Value: proto.Float64(2)}},
				{Gauge: &dto.Gauge{Value: proto.Float64(3)}},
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
				{Gauge: &dto.Gauge{Value: proto.Float64(7)}},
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

	values, seen, droppedByName := collectMetricValues(metricFamilies)

	if got := values[podmetrics.InboundActiveRequests]; got != 5 {
		t.Fatalf("inbound_active_requests total = %v, want 5", got)
	}
	if !seen[podmetrics.InboundActiveRequests] {
		t.Fatal("inbound_active_requests should be marked as seen")
	}
	if got := values[podmetrics.OutboundActiveRequests]; got != 4 {
		t.Fatalf("outbound_active_requests total = %v, want 4", got)
	}
	if !seen[podmetrics.OutboundActiveRequests] {
		t.Fatal("outbound_active_requests should be marked as seen")
	}
	if got := values[podmetrics.ActiveConnections]; got != 12 {
		t.Fatalf("active_connections total = %v, want 12", got)
	}
	if !seen[podmetrics.ActiveConnections] {
		t.Fatal("active_connections should be marked as seen")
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

	values, seen, _ := collectMetricValues([]*dto.MetricFamily{gauge})
	if _, ok := values[podmetrics.InboundActiveRequests]; ok || seen[podmetrics.InboundActiveRequests] {
		t.Fatalf("gauge without a value was observed: values=%v, seen=%v", values, seen)
	}

	gauge.Metric[0].Gauge.Value = proto.Float64(0)
	values, seen, _ = collectMetricValues([]*dto.MetricFamily{gauge})
	if !seen[podmetrics.InboundActiveRequests] || values[podmetrics.InboundActiveRequests] != 0 {
		t.Fatalf("explicit zero was not observed: values=%v, seen=%v", values, seen)
	}
}
