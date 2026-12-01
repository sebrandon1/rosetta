package rosetta

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/spoof"
)

// uwlChannel is the catalog's user-workload monitoring source channel.
const uwlChannel = "uwl_metrics_list.yaml"

// TestEvaluateWholeCatalogSpoofed drives every mapping in the catalog through
// the engine against spoofed Thanos data. Every one of the 308 mappings must
// produce records, with no rejection or diagnostic.
func TestEvaluateWholeCatalogSpoofed(t *testing.T) {
	c := defaultCatalog(t)
	opts := simulateVerification(t, c)
	cluster := scope.Cluster{Name: "spoke-1"}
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
	for _, r := range res.Rejections {
		t.Errorf("%s: unexpected rejection %s: %s", r.Name, r.Code, r.Detail)
	}
	for _, d := range res.Diagnostics {
		t.Errorf("%s: unexpected diagnostic %s: %s", d.Name, d.Code, d.Detail)
	}

	if len(withRecords) != len(c.Mappings) {
		t.Errorf("%d of %d mappings produced records", len(withRecords), len(c.Mappings))
	}
}

// simulateVerification marks as verified, for this test only, every check
// that production code requires before running a mapping: the user-workload
// source binding (41 mappings), recording-rule provenance and BareMetalHost
// identity (9). It also re-enables the 8 deprecated kube-state-metrics names
// that overrides disable, so every one of the 308 mappings produces records.
// Production code still refuses or disables all of these;
// TestEvaluateRejections covers that.
func simulateVerification(t *testing.T, c *catalog.Catalog) render.Options {
	t.Helper()
	verified := 0
	for _, m := range c.Mappings {
		if len(m.RecordingRuleRequirement) > 0 || m.QueryScopeRequirement != "" {
			m.RecordingRuleRequirement, m.QueryScopeRequirement = nil, ""
			verified++
		}
	}
	if verified != 9 {
		t.Fatalf("simulated verification for %d mappings, want 9", verified)
	}
	reenabled := 0
	for _, m := range c.Mappings {
		if m.Disabled != "" {
			m.Disabled = ""
			reenabled++
		}
	}
	if reenabled != 8 {
		t.Fatalf("re-enabled %d disabled mappings, want 8", reenabled)
	}
	bindings := render.LegacyCollectorBindings()
	bindings[uwlChannel] = render.SourceBinding{}
	return render.Options{SourceBindings: bindings}
}
