// internal/provider/pods_provider.go
package provider

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"

	custommetrics "k8s.io/metrics/pkg/apis/custom_metrics"
	cmprovider "sigs.k8s.io/custom-metrics-apiserver/pkg/provider"

	"activescale/internal/podmetrics"
)

type metricStore interface {
	GetGauge(ctx context.Context, podIdentity, metric string) (podmetrics.Sample, bool, error)
	GetGauges(ctx context.Context, podIdentities []string, metric string) (map[string]podmetrics.Sample, error)
}

type PodsProvider struct {
	kube  kubernetes.Interface
	store metricStore

	logOnce     sync.Once
	logEvery    time.Duration
	queryCount  uint64
	resultCount uint64
}

func NewPodsProvider(kube kubernetes.Interface, store metricStore, logEvery time.Duration) *PodsProvider {
	return &PodsProvider{
		kube:     kube,
		store:    store,
		logEvery: logEvery,
	}
}

var podGroupResource = schema.GroupResource{Resource: "pods"}

func supportsMetric(info cmprovider.CustomMetricInfo) bool {
	return info.GroupResource == podGroupResource && info.Namespaced && slices.Contains(podmetrics.Names(), info.Metric)
}

func (p *PodsProvider) GetMetricBySelector(
	ctx context.Context,
	namespace string,
	selector labels.Selector,
	info cmprovider.CustomMetricInfo,
	metricSelector labels.Selector,
) (*custommetrics.MetricValueList, error) {
	_ = metricSelector
	if !supportsMetric(info) || namespace == "" {
		return nil, cmprovider.NewMetricNotFoundError(info.GroupResource, info.Metric)
	}
	p.logOnce.Do(func() {
		go p.logSummary()
	})
	atomic.AddUint64(&p.queryCount, 1)

	// Pod 목록 조회
	klog.V(2).Infof("custom metrics query namespace=%s metric=%s selector=%s", namespace, info.Metric, selector.String())
	pods, err := p.kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector.String(),
	})
	if err != nil {
		return nil, err
	}

	queryTime := time.Now()
	podIdentities := make([]string, len(pods.Items))
	for i, pod := range pods.Items {
		podIdentities[i] = podmetrics.PodIdentity(pod.Name, namespace)
	}
	samples, err := p.store.GetGauges(ctx, podIdentities, info.Metric)
	if err != nil {
		return nil, err
	}

	out := &custommetrics.MetricValueList{
		Items: make([]custommetrics.MetricValue, 0, len(pods.Items)),
	}

	for i, pod := range pods.Items {
		sample, ok := samples[podIdentities[i]]
		if !ok {
			continue
		}

		mv := custommetrics.MetricValue{
			DescribedObject: custommetrics.ObjectReference{
				APIVersion: "v1",
				Kind:       "Pod",
				Namespace:  namespace,
				Name:       pod.Name,
			},
			Metric: custommetrics.MetricIdentifier{
				Name: info.Metric,
			},
			Timestamp: sampleTimestamp(sample, queryTime),
			Value:     *resource.NewQuantity(int64(sample.Value), resource.DecimalSI), // rq_active는 보통 정수 성격
		}
		out.Items = append(out.Items, mv)
	}

	atomic.AddUint64(&p.resultCount, uint64(len(out.Items)))
	klog.V(2).Infof("custom metrics result count=%d namespace=%s metric=%s selector=%s", len(out.Items), namespace, info.Metric, selector.String())
	return out, nil
}

// GetMetricByName는 /pods/<pod>/metric 요청용. * 요청만 쓸 거면 없어도 되지만 구현 권장.
func (p *PodsProvider) GetMetricByName(
	ctx context.Context,
	name types.NamespacedName,
	info cmprovider.CustomMetricInfo,
	metricSelector labels.Selector,
) (*custommetrics.MetricValue, error) {
	_ = metricSelector
	if !supportsMetric(info) || name.Namespace == "" {
		return nil, cmprovider.NewMetricNotFoundError(info.GroupResource, info.Metric)
	}

	p.logOnce.Do(func() {
		go p.logSummary()
	})
	atomic.AddUint64(&p.queryCount, 1)
	klog.V(2).Infof("custom metrics query namespace=%s pod=%s metric=%s", name.Namespace, name.Name, info.Metric)
	podIdentity := podmetrics.PodIdentity(name.Name, name.Namespace)
	sample, ok, err := p.store.GetGauge(ctx, podIdentity, info.Metric)
	if err != nil {
		return nil, err
	}
	if !ok {
		// Return a typed not-found so the aggregation layer treats this as missing data,
		// not as an internal provider failure.
		klog.V(2).Infof("custom metrics result empty namespace=%s pod=%s metric=%s", name.Namespace, name.Name, info.Metric)
		return nil, cmprovider.NewMetricNotFoundForError(info.GroupResource, info.Metric, name.Name)
	}

	mv := &custommetrics.MetricValue{
		DescribedObject: custommetrics.ObjectReference{
			APIVersion: "v1",
			Kind:       "Pod",
			Namespace:  name.Namespace,
			Name:       name.Name,
		},
		Metric:    custommetrics.MetricIdentifier{Name: info.Metric},
		Timestamp: sampleTimestamp(sample, time.Now()),
		Value:     *resource.NewQuantity(int64(sample.Value), resource.DecimalSI),
	}
	klog.V(2).Infof("custom metrics result namespace=%s pod=%s metric=%s", name.Namespace, name.Name, info.Metric)
	atomic.AddUint64(&p.resultCount, 1)
	return mv, nil
}

func sampleTimestamp(sample podmetrics.Sample, queryTime time.Time) metav1.Time {
	// Legacy Redis values lack a collection time.
	if sample.Timestamp.IsZero() {
		return metav1.NewTime(queryTime)
	}
	return metav1.NewTime(sample.Timestamp)
}

func (p *PodsProvider) logSummary() {
	ticker := time.NewTicker(p.logEvery)
	defer ticker.Stop()

	for range ticker.C {
		queries := atomic.SwapUint64(&p.queryCount, 0)
		results := atomic.SwapUint64(&p.resultCount, 0)
		klog.Infof("custom metrics queries in last %s: %d, returned items: %d", p.logEvery, queries, results)
	}
}

// Framework가 원하는 “지원 metric 선언”
func (p *PodsProvider) ListAllMetrics() []cmprovider.CustomMetricInfo {
	infos := make([]cmprovider.CustomMetricInfo, 0, len(podmetrics.Names()))
	for _, metricName := range podmetrics.Names() {
		infos = append(infos, cmprovider.CustomMetricInfo{
			GroupResource: podGroupResource,
			Metric:        metricName,
			Namespaced:    true,
		})
	}
	return infos
}
