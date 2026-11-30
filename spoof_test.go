package rosetta

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/spoof"
)

// TestEvaluateWholeCatalogSpoofed drives every mapping in the catalog through
// the engine against spoofed Thanos data. Every mapping must either produce
// records with no rejection, or be refused for an explicit reason.
func TestEvaluateWholeCatalogSpoofed(t *testing.T) {
	c := defaultCatalog(t)
	cluster := scope.Cluster{Name: "spoke-1"}
	opts := render.Options{SourceBindings: render.LegacyCollectorBindings()}
	fx, err := spoof.Fixture(c, cluster, []string{"node-0", "node-1", "node-2"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Catalog: c, Querier: fx, Resolver: spoof.Resolver{}, Render: opts}

	ids := make([]string, len(c.Mappings))
	for i, m := range c.Mappings {
		ids[i] = m.DefinitionID
	}
	res, err := e.Evaluate(context.Background(), Request{DefinitionIDs: ids, Clusters: []scope.Cluster{cluster}, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}

	withRecords := map[string]bool{}
	for _, r := range res.Records {
		withRecords[r.PerformanceMeasurementDefinitionID] = true
		if r.IsSuspect {
			t.Errorf("%s: spoofed value %v flagged suspect", r.PerformanceMeasurementDefinitionID, r.MeasurementValue)
		}
	}
	codes := map[Code]int{}
	for _, r := range res.Rejections {
		codes[r.Code]++
		if withRecords[r.DefinitionID] {
			t.Errorf("%s: has both records and a rejection (%s)", r.Name, r.Code)
		}
		switch r.Code {
		case CodeUnresolvedBinding, CodeUnsupported, CodeDisabled:
		default:
			t.Errorf("%s: unexpected rejection %s: %s", r.Name, r.Code, r.Detail)
		}
	}
	for _, d := range res.Diagnostics {
		t.Errorf("%s: unexpected diagnostic %s: %s", d.Name, d.Code, d.Detail)
	}

	const records Code = "records"
	want := map[Code]int{records: 250, CodeUnresolvedBinding: 41, CodeUnsupported: 9, CodeDisabled: 8}
	got := map[Code]int{records: len(withRecords)}
	for k, v := range codes {
		got[k] = v
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d", k, got[k], v)
		}
	}
	if total := len(withRecords) + len(res.Rejections); total != len(c.Mappings) {
		t.Errorf("accounted for %d mappings, want %d", total, len(c.Mappings))
	}
}
