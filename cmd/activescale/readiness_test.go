package main

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

func TestReadinessWaitsForMetricsHTTPS(t *testing.T) {
	var ready atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" || r.Header.Get("Authorization") != "Bearer loopback-test" {
			w.WriteHeader(http.StatusUnauthorized)
		} else if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	checkMetricsAPI, err := metricsAPIReadinessCheck(&rest.Config{
		Host:        server.URL,
		BearerToken: "loopback-test",
		TLSClientConfig: rest.TLSClientConfig{
			CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	success := func(context.Context) error { return nil }
	handler := readinessHandler(readinessTimeout,
		readinessCheck{"Redis PING", success},
		readinessCheck{"Kubernetes /version", success},
		readinessCheck{"Custom Metrics HTTPS /readyz", checkMetricsAPI},
	)

	for _, want := range []int{http.StatusServiceUnavailable, http.StatusOK} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
		if recorder.Code != want {
			t.Fatalf("ready = %t, response = %d, want %d", ready.Load(), recorder.Code, want)
		}
		ready.Store(true)
	}
}

func TestReadinessRunsChecksConcurrentlyAndCancelsOnRedisFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan context.Context, 3)
	canceled := make(chan error, 2)
	failRedis := make(chan struct{})

	waitForCancellation := func(ctx context.Context) error {
		started <- ctx
		<-ctx.Done()
		canceled <- ctx.Err()
		return ctx.Err()
	}
	handler := readinessHandler(time.Hour,
		readinessCheck{"Redis PING", func(ctx context.Context) error {
			started <- ctx
			select {
			case <-failRedis:
				return errors.New("Redis unavailable")
			case <-ctx.Done():
				return ctx.Err()
			}
		}},
		readinessCheck{"Kubernetes /version", waitForCancellation},
		readinessCheck{"Custom Metrics HTTPS /readyz", waitForCancellation},
	)
	response := readinessResponse(ctx, handler)

	deadline, _ := ctx.Deadline()
	for range 3 {
		select {
		case checkCtx := <-started:
			if got, ok := checkCtx.Deadline(); !ok || !got.Equal(deadline) {
				t.Fatalf("check deadline = %v, want %v", got, deadline)
			}
		case <-ctx.Done():
			t.Fatal("all checks must start before any check returns")
		}
	}
	close(failRedis)
	select {
	case status := <-response:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("response = %d, want 503", status)
		}
	case <-ctx.Done():
		t.Fatal("readiness waited for the deadline after Redis failed")
	}
	for range 2 {
		select {
		case err := <-canceled:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("check ended with %v, want cancellation", err)
			}
		case <-ctx.Done():
			t.Fatal("remaining check was not canceled")
		}
	}
}

func TestReadinessDeadlineBoundsSlowCheck(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	handler := readinessHandler(50*time.Millisecond, readinessCheck{"slow check", func(context.Context) error {
		<-release
		return nil
	}})

	select {
	case status := <-readinessResponse(t.Context(), handler):
		if status != http.StatusServiceUnavailable {
			t.Fatalf("response = %d, want 503", status)
		}
	case <-time.After(time.Second):
		t.Fatal("readiness waited for a check after the shared deadline")
	}
}

func readinessResponse(ctx context.Context, handler http.HandlerFunc) <-chan int {
	response := make(chan int, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
		response <- recorder.Code
	}()
	return response
}
