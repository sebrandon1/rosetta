//go:build integration

package integration

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
)

// seededMetrics are the metric names served by
// integration/manifests/seeded-exporter.yaml. Keep in sync with that file.
var seededMetrics = []string{"cluster:capacity_cpu_cores:sum", "node_memory_MemTotal_bytes"}

// TestPresenceSeeded runs the presence check on the seeded kind cluster. Only
// the seeded series carry the cluster label, so the measures reported PRESENT
// must be exactly the runnable ones whose every source metric is seeded.
func TestPresenceSeeded(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)
	if c.Mode != "kind" || !c.Seed {
		t.Skip("seeded presence runs on kind with ROSETTA_INTEGRATION_SEED=1")
	}
	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	eng := &rosetta.Engine{
		Catalog:     cat,
		Querier:     c.client(),
		Render:      render.Options{SourceBindings: render.LegacyCollectorBindings()},
		Concurrency: c.Concurrency,
	}
	report, err := eng.CheckPresence(context.Background(), []scope.Cluster{{Name: c.Cluster}}, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}

	var got, want []string
	for i, m := range report.Measures {
		switch m.Status {
		case rosetta.PresenceQueryFailed:
			t.Errorf("%s: presence query failed: %s", m.Name, m.Detail)
		case rosetta.PresencePresent:
			got = append(got, m.Name)
		}
		if m.Status != rosetta.PresenceNotRunnable && allSeeded(cat.Mappings[i].SourceMetrics) {
			want = append(want, m.Name)
		}
	}
	if len(want) == 0 {
		t.Fatal("no runnable mapping uses only seeded metrics; the expectation is vacuous")
	}
	if !slices.Equal(got, want) {
		t.Errorf("present measures = %v, want %v", got, want)
	}
	t.Logf("presence counts: %v; present: %v", report.Counts(), got)
}

func allSeeded(sources []string) bool {
	for _, s := range sources {
		if !slices.Contains(seededMetrics, s) {
			return false
		}
	}
	return true
}
