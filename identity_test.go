package rosetta

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

func TestIdentityAggregationDiagnostic(t *testing.T) {
	c := defaultCatalog(t)
	m, ok := c.ByName(catalog.ClassKubernetesNode, "cpuUtilization")
	if !ok {
		t.Fatal("cpuUtilization not found")
	}
	m.PromQL = `sum by (cluster) (metric{${scope}})`
	m.IdentityLabels = []string{"cluster", "node"}
	m.SourceChannel = render.ChannelPlatformAllowlist
	m.SourceScopeRequirement = nil
	m.SumBy = nil

	eng := &Engine{
		Catalog:  c,
		Querier:  stubQuerier{res: identityResult()},
		Resolver: project.StaticResolver{},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := Request{
		DefinitionIDs: []string{m.DefinitionID},
		Clusters:      []scope.Cluster{{Name: "spoke-1"}},
		At:            time.Now(),
	}

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(res.Diagnostics, CodeIdentityAggregation) {
		t.Fatalf("diagnostics = %+v, want %s", res.Diagnostics, CodeIdentityAggregation)
	}

	eng.Render.AggregateByIdentity = true
	res, err = eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if hasDiagnostic(res.Diagnostics, CodeIdentityAggregation) {
		t.Errorf("aggregate-by-identity should wrap the expression, got %+v", res.Diagnostics)
	}
}

func identityResult() thanos.Result {
	return thanos.Result{Samples: []thanos.Sample{{
		Labels:    map[string]string{"cluster": "spoke-1", "node": "node-0"},
		Value:     42,
		Timestamp: time.Now(),
	}}}
}

func hasDiagnostic(diagnostics []Diagnostic, code Code) bool {
	for _, d := range diagnostics {
		if d.Code == code {
			return true
		}
	}
	return false
}
