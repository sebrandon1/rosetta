//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
)

// TestResolutionModes runs one catalog query under every combination of
// max_source_resolution and partial_response the client supports, instant and
// range. Every combination must be accepted by the live API. The logged series
// and point counts show whether a mode changes what the hub returns.
func TestResolutionModes(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)

	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.ByName(catalog.ClassNodeCluster, "clusterCpuCapacityCores")
	if !ok {
		t.Fatal("clusterCpuCapacityCores not in catalog")
	}
	q, err := render.Render(m, scope.Cluster{Name: c.Cluster}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("query: %s", q)

	end := time.Now()
	start := end.Add(-6 * time.Hour)
	for _, res := range []string{"", "auto", "5m", "1h"} {
		for _, partial := range []bool{false, true} {
			cl := c.client()
			cl.MaxSourceResolution, cl.AllowPartialResponse = res, partial

			ctx, cancel := context.WithTimeout(context.Background(), c.QueryTimeout)
			r, err := cl.Query(ctx, q, end)
			if err != nil {
				cancel()
				t.Errorf("instant res=%q partial=%v: %v", res, partial, err)
				continue
			}
			rr, err := cl.QueryRange(ctx, q, start, end, 5*time.Minute)
			cancel()
			if err != nil {
				t.Errorf("range res=%q partial=%v: %v", res, partial, err)
				continue
			}
			points := 0
			for _, s := range rr.Series {
				points += len(s.Points)
			}
			t.Logf("res=%-4q partial=%-5v instant: %d series %d warnings | range 6h/5m: %d series %d points %d warnings",
				res, partial, len(r.Samples), len(r.Warnings), len(rr.Series), points, len(rr.Warnings))
		}
	}
}
