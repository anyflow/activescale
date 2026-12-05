package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

type readinessCheck struct {
	name string
	run  func(context.Context) error
}

func readinessHandler(timeout time.Duration, checks ...readinessCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if err := runReadinessChecks(ctx, checks); err != nil {
			klog.Warningf("readiness check failed: %v", err)
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready"))
	}
}

func runReadinessChecks(ctx context.Context, checks []readinessCheck) error {
	// A probe can finish before every check returns.
	results := make(chan error, len(checks))
	for _, check := range checks {
		go func() {
			err := check.run(ctx)
			if err != nil {
				err = fmt.Errorf("%s: %w", check.name, err)
			}
			results <- err
		}()
	}
	for range checks {
		select {
		case err := <-results:
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func metricsAPIReadinessCheck(loopback *rest.Config) (func(context.Context) error, error) {
	client, err := rest.HTTPClientFor(loopback)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, loopback.Host+"/readyz", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}, nil
}
