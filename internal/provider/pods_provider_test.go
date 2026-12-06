package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/emicklei/go-restful/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	genericapi "k8s.io/apiserver/pkg/endpoints"
	genericfilters "k8s.io/apiserver/pkg/endpoints/filters"
	genericserver "k8s.io/apiserver/pkg/server"
	"k8s.io/client-go/kubernetes/fake"
	metricsv1beta2 "k8s.io/metrics/pkg/apis/custom_metrics/v1beta2"
	"sigs.k8s.io/custom-metrics-apiserver/pkg/apiserver"
	"sigs.k8s.io/custom-metrics-apiserver/pkg/apiserver/installer"
	cmprovider "sigs.k8s.io/custom-metrics-apiserver/pkg/provider"
	metricstorage "sigs.k8s.io/custom-metrics-apiserver/pkg/registry/custom_metrics"

	"activescale/internal/podmetrics"
)

type fakeMetricStore struct {
	values      map[string]podmetrics.Sample
	singleReads int
	batchReads  int
}

func (s *fakeMetricStore) GetGauge(_ context.Context, podIdentity, _ string) (podmetrics.Sample, bool, error) {
	s.singleReads++
	return s.sample(podIdentity)
}

func (s *fakeMetricStore) GetGauges(_ context.Context, podIdentities []string, _ string) (map[string]podmetrics.Sample, error) {
	s.batchReads++
	values := make(map[string]podmetrics.Sample)
	for _, podIdentity := range podIdentities {
		value, found, err := s.sample(podIdentity)
		if err != nil {
			return nil, err
		}
		if found {
			values[podIdentity] = value
		}
	}
	return values, nil
}

func (s *fakeMetricStore) sample(podIdentity string) (podmetrics.Sample, bool, error) {
	if podIdentity == "storage-error.test" {
		return podmetrics.Sample{}, false, errors.New("Redis is unavailable")
	}
	value, found := s.values[podIdentity]
	return value, found, nil
}

func TestCustomMetricsHTTP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		status int
		values map[string]int64
	}{
		{"partial selector", "/namespaces/test/pods/*/" + podmetrics.InboundActiveRequests + "?labelSelector=app%3Dmixed", http.StatusOK, map[string]int64{"idle": 0, "busy.v2": 7}},
		{"selector distinguishes namespaces", "/namespaces/other/pods/*/" + podmetrics.InboundActiveRequests + "?labelSelector=app%3Dmixed", http.StatusOK, map[string]int64{"busy.v2": 12}},
		{"no samples for selected Pod", "/namespaces/test/pods/*/" + podmetrics.InboundActiveRequests + "?labelSelector=app%3Dmissing", http.StatusOK, map[string]int64{}},
		{"no selected Pods", "/namespaces/test/pods/*/" + podmetrics.InboundActiveRequests + "?labelSelector=app%3Dunmatched", http.StatusOK, map[string]int64{}},
		{"named zero", "/namespaces/test/pods/idle/" + podmetrics.InboundActiveRequests, http.StatusOK, map[string]int64{"idle": 0}},
		{"named Pod with a dot", "/namespaces/test/pods/busy.v2/" + podmetrics.InboundActiveRequests, http.StatusOK, map[string]int64{"busy.v2": 7}},
		{"same Pod name in another namespace", "/namespaces/other/pods/busy.v2/" + podmetrics.InboundActiveRequests, http.StatusOK, map[string]int64{"busy.v2": 12}},
		{"named missing", "/namespaces/test/pods/uncollected/" + podmetrics.InboundActiveRequests, http.StatusNotFound, nil},
		{"unsupported selector metric", "/namespaces/test/pods/*/unknown", http.StatusNotFound, nil},
		{"unsupported named metric", "/namespaces/test/pods/idle/unknown", http.StatusNotFound, nil},
		{"unsupported selector resource", "/namespaces/test/services/*/" + podmetrics.InboundActiveRequests, http.StatusNotFound, nil},
		{"unsupported named resource", "/namespaces/test/services/idle/" + podmetrics.InboundActiveRequests, http.StatusNotFound, nil},
		{"non-core Pod resource", "/namespaces/test/pods.example.org/idle/" + podmetrics.InboundActiveRequests, http.StatusNotFound, nil},
		{"selector storage error", "/namespaces/test/pods/*/" + podmetrics.InboundActiveRequests + "?labelSelector=app%3Dbroken", http.StatusInternalServerError, nil},
		{"named storage error", "/namespaces/test/pods/storage-error/" + podmetrics.InboundActiveRequests, http.StatusInternalServerError, nil},
	}

	otherPod := testPod("busy.v2", "mixed")
	otherPod.Namespace = "other"
	kube := fake.NewSimpleClientset(
		testPod("idle", "mixed"),
		testPod("busy.v2", "mixed"),
		otherPod,
		testPod("expired", "mixed"),
		testPod("uncollected", "missing"),
		testPod("storage-error", "broken"),
	)
	store := &fakeMetricStore{values: map[string]podmetrics.Sample{
		"idle.test":     {Value: 0},
		"busy.v2.test":  {Value: 7, Timestamp: time.Unix(1796518800, 0)},
		"busy.v2.other": {Value: 12, Timestamp: time.Unix(1796518801, 0)},
	}}
	provider := NewPodsProvider(kube, store, time.Hour)
	handler := customMetricsHandler(t, provider)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/apis/custom.metrics.k8s.io/v1beta2"+test.path, nil)
			response := httptest.NewRecorder()
			queryStart := time.Now().Truncate(time.Second)
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			if test.name == "partial selector" && (store.batchReads != 1 || store.singleReads != 0) {
				t.Fatalf("selector made %d batch reads and %d single reads, want one batch read", store.batchReads, store.singleReads)
			}
			if test.status != http.StatusOK {
				return
			}

			var list metricsv1beta2.MetricValueList
			if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			if list.Items == nil {
				t.Fatalf("expected an items array: %s", response.Body.String())
			}
			values := make(map[string]int64, len(list.Items))
			for _, item := range list.Items {
				pod := item.DescribedObject
				values[pod.Name] = item.Value.Value()
				sample := store.values[podmetrics.PodIdentity(pod.Name, pod.Namespace)]
				if sample.Timestamp.IsZero() {
					if item.Timestamp.Time.Before(queryStart) || item.Timestamp.Time.After(time.Now()) {
						t.Errorf("legacy sample timestamp = %s, want the query time", item.Timestamp.Time)
					}
				} else if !item.Timestamp.Time.Equal(sample.Timestamp) {
					t.Errorf("%s timestamp = %s, want %s", pod.Name, item.Timestamp.Time, sample.Timestamp)
				}
			}
			if !reflect.DeepEqual(values, test.values) || len(list.Items) != len(test.values) {
				t.Errorf("values = %v, want %v: %s", values, test.values, response.Body.String())
			}
		})
	}
}

func testPod(name, app string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "test",
		Name:      name,
		Labels:    map[string]string{"app": app},
	}}
}

func customMetricsHandler(t *testing.T, provider *PodsProvider) http.Handler {
	t.Helper()

	scheme := apiserver.Scheme
	group := installer.MetricsAPIGroupVersion{
		DynamicStorage: metricstorage.NewREST(provider),
		APIGroupVersion: &genericapi.APIGroupVersion{
			Root:            genericserver.APIGroupPrefix,
			GroupVersion:    metricsv1beta2.SchemeGroupVersion,
			ParameterCodec:  runtime.NewParameterCodec(scheme),
			Serializer:      apiserver.Codecs,
			Creater:         scheme,
			Convertor:       scheme,
			UnsafeConvertor: runtime.UnsafeObjectConvertor(scheme),
			Typer:           scheme,
			Namer:           runtime.Namer(meta.NewAccessor()),
		},
		ResourceLister: cmprovider.NewCustomMetricResourceLister(provider),
		Handlers:       &installer.CMHandlers{},
	}
	container := restful.NewContainer()
	container.Router(restful.CurlyRouter{})
	if err := group.InstallREST(container); err != nil {
		t.Fatal(err)
	}
	resolver := genericserver.NewRequestInfoResolver(&genericserver.Config{})
	return genericfilters.WithRequestInfo(container.ServeMux, resolver)
}
