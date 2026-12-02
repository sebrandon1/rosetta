//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

// renderedQueries renders every catalog mapping and returns the unique PromQL
// strings mapped to the definition IDs that produce them. Mappings that cannot
// render are classified; a render error that is not one of the catalog's known
// refusals fails the test.
func renderedQueries(t *testing.T, c config) map[string][]string {
	t.Helper()
	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	sc := scope.Cluster{Name: c.Cluster}
	opts := render.Options{SourceBindings: render.LegacyCollectorBindings()}

	queries := map[string][]string{}
	counts := map[string]int{}
	for _, m := range cat.Mappings {
		q, rerr := render.Render(m, sc, opts)
		if rerr != nil {
			switch {
			case errors.Is(rerr, render.ErrDisabled):
				counts["disabled"]++
			case errors.Is(rerr, render.ErrUnresolvedSourceBinding):
				counts["unresolved"]++
			case errors.Is(rerr, render.ErrUnsupported):
				counts["unsupported"]++
			case errors.Is(rerr, scope.ErrEmptyScope):
				counts["empty-scope"]++
				t.Errorf("%s: unexpected empty scope", m.Name)
			default:
				t.Errorf("%s: unexpected render error: %v", m.Name, rerr)
			}
			continue
		}
		counts["rendered"]++
		queries[q] = append(queries[q], m.DefinitionID)
	}
	if counts["rendered"] == 0 {
		t.Fatal("no catalog mapping rendered")
	}
	t.Logf("render classification: %v; unique queries: %d", counts, len(queries))
	return queries
}

// forEachQuery runs fn over every unique query with bounded concurrency and
// collects the failures.
func forEachQuery(t *testing.T, c config, queries map[string][]string, fn func(ctx context.Context, q string) error) {
	t.Helper()
	type job struct {
		q   string
		ids []string
	}
	jobs := make(chan job)
	var (
		mu    sync.Mutex
		fails []string
		wg    sync.WaitGroup
	)
	conc := max(c.Concurrency, 1)
	for range conc {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				ctx, cancel := context.WithTimeout(context.Background(), c.QueryTimeout)
				err := fn(ctx, j.q)
				cancel()
				if err != nil {
					mu.Lock()
					fails = append(fails, fmt.Sprintf("query %q (defs %v): %v", j.q, j.ids, err))
					mu.Unlock()
				}
			}
		}()
	}
	for q, ids := range queries {
		jobs <- job{q, ids}
	}
	close(jobs)
	wg.Wait()

	if len(fails) > 0 {
		for _, f := range fails {
			t.Error(f)
		}
		t.Fatalf("%d of %d queries were rejected", len(fails), len(queries))
	}
}

// TestConformanceQueries proves every rendered measure is accepted by a real
// Prometheus/Thanos. An empty result is success; a rejected query is failure.
func TestConformanceQueries(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)
	client := c.client()
	queries := renderedQueries(t, c)
	at := time.Now()

	forEachQuery(t, c, queries, func(ctx context.Context, q string) error {
		if _, err := client.Query(ctx, q, at); err != nil {
			if errors.Is(err, thanos.ErrQuery) {
				return fmt.Errorf("PromQL rejected: %w", err)
			}
			return fmt.Errorf("query failed: %w", err)
		}
		return nil
	})
}

// TestConformanceRange exercises the range endpoint with a PresenceGuard
// wrapper around each rendered query.
func TestConformanceRange(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)
	client := c.client()
	queries := renderedQueries(t, c)
	now := time.Now()
	start := now.Add(-5 * time.Minute)

	forEachQuery(t, c, queries, func(ctx context.Context, q string) error {
		guard := render.PresenceGuard(q, 5*time.Minute)
		if _, err := client.QueryRange(ctx, guard, start, now, 30*time.Second); err != nil {
			if errors.Is(err, thanos.ErrQuery) {
				return fmt.Errorf("range PromQL rejected: %w", err)
			}
			return fmt.Errorf("range query failed: %w", err)
		}
		return nil
	})
}

// TestOCPTLSClient proves the real OpenShift thanos-querier client path: TLS
// with skip-verify plus a bearer token. It is independent of catalog content.
func TestOCPTLSClient(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)
	if c.Mode != "ocp" {
		t.Skip("OpenShift TLS client test runs only in ocp mode")
	}
	res, err := c.client().Query(context.Background(), "vector(1)", time.Now())
	if err != nil {
		t.Fatalf("vector(1) over TLS failed: %v", err)
	}
	if len(res.Samples) != 1 || res.Samples[0].Value != 1 {
		t.Fatalf("vector(1) = %+v, want one sample valued 1", res.Samples)
	}
}
