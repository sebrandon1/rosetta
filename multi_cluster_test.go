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

type multiQuerier struct {
	samples []thanos.Sample
	matrix  []thanos.Matrix
	calls   int
}

func (q *multiQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	q.calls++
	return thanos.Result{Samples: q.samples}, nil
}

func (q *multiQuerier) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (thanos.RangeResult, error) {
	q.calls++
	return thanos.RangeResult{Series: q.matrix}, nil
}

func TestMultiClusterScopeSplitsResults(t *testing.T) {
	eng, req, q := multiEngine(t, time.Now())
	outcomes := collect(t, eng, req)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want one per cluster", len(outcomes))
	}
	seen := map[string]int{}
	for _, o := range outcomes {
		seen[o.Cluster] = len(o.Records)
	}
	if seen["spoke-1"] != 1 || seen["spoke-2"] != 1 {
		t.Errorf("records per cluster = %v, want one each", seen)
	}
	if q.calls != 1 {
		t.Errorf("queries = %d, want one query covering both clusters", q.calls)
	}
	if got := eng.QueryCount(req); got != 1 {
		t.Errorf("QueryCount = %d, want 1", got)
	}
}

func TestMultiClusterScopeRangeSplitsResults(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	eng, req, q := multiEngine(t, at)
	req.Range = &Range{Start: at, End: at, Step: time.Minute}
	labels1 := map[string]string{"cluster": "spoke-1", "node": "node-0"}
	labels2 := map[string]string{"cluster": "spoke-2", "node": "node-0"}
	q.matrix = []thanos.Matrix{
		{Labels: labels1, Points: []thanos.Sample{{Labels: labels1, Timestamp: at, Value: 42}}},
		{Labels: labels2, Points: []thanos.Sample{{Labels: labels2, Timestamp: at, Value: 42}}},
	}

	outcomes := collect(t, eng, req)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want one per cluster", len(outcomes))
	}
	for _, o := range outcomes {
		if len(o.Records) != 1 {
			t.Errorf("cluster %s records = %d, want 1", o.Cluster, len(o.Records))
		}
	}
	if q.calls != 1 {
		t.Errorf("queries = %d, want one range query", q.calls)
	}
}

func TestMultiClusterScopeMissingCluster(t *testing.T) {
	eng, req, q := multiEngine(t, time.Now())
	q.samples = q.samples[:1]

	outcomes := collect(t, eng, req)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want one per cluster", len(outcomes))
	}
	for _, o := range outcomes {
		switch o.Cluster {
		case "spoke-1":
			if len(o.Records) != 1 {
				t.Errorf("spoke-1 records = %d, want 1", len(o.Records))
			}
		case "spoke-2":
			if len(o.Rejections) != 1 || o.Rejections[0].Code != CodeDataUnavailable {
				t.Errorf("spoke-2 rejections = %+v, want DATA_UNAVAILABLE", o.Rejections)
			}
		}
	}
}

func TestMultiClusterScopeRangeMissingCluster(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	eng, req, q := multiEngine(t, at)
	req.Range = &Range{Start: at, End: at, Step: time.Minute}
	labels := map[string]string{"cluster": "spoke-1", "node": "node-0"}
	q.matrix = []thanos.Matrix{{
		Labels: labels,
		Points: []thanos.Sample{{Labels: labels, Timestamp: at, Value: 42}},
	}}

	outcomes := collect(t, eng, req)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want one per cluster", len(outcomes))
	}
	for _, o := range outcomes {
		if o.Cluster == "spoke-2" && (len(o.Rejections) != 1 || o.Rejections[0].Code != CodeDataUnavailable) {
			t.Errorf("spoke-2 rejections = %+v, want DATA_UNAVAILABLE", o.Rejections)
		}
	}
}

func TestQueryCountWithoutCatalog(t *testing.T) {
	if got := (&Engine{}).QueryCount(Request{}); got != 0 {
		t.Errorf("QueryCount = %d, want 0", got)
	}
}

func TestEmptyClusterScopeStillRefused(t *testing.T) {
	eng, req, _ := multiEngine(t, time.Now())
	req.Clusters = []scope.Cluster{{}}

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeEmptyScope {
		t.Fatalf("rejections = %+v, want one EMPTY_SCOPE", res.Rejections)
	}
}

func multiEngine(t *testing.T, at time.Time) (*Engine, Request, *multiQuerier) {
	t.Helper()
	c := defaultCatalog(t)
	m, ok := c.ByName(catalog.ClassKubernetesNode, "cpuUtilization")
	if !ok {
		t.Fatal("cpuUtilization not found")
	}
	m.PromQL = `metric{${scope}}`
	m.IdentityLabels = []string{"cluster", "node"}
	m.SourceChannel = render.ChannelPlatformAllowlist
	m.SourceScopeRequirement = nil
	m.SumBy = nil

	q := &multiQuerier{samples: []thanos.Sample{
		{Labels: map[string]string{"cluster": "spoke-1", "node": "node-0"}, Value: 42, Timestamp: at},
		{Labels: map[string]string{"cluster": "spoke-2", "node": "node-0"}, Value: 42, Timestamp: at},
	}}
	eng := &Engine{
		Catalog: c,
		Querier: q,
		Resolver: project.StaticResolver{
			project.Key(catalog.ClassKubernetesNode, "spoke-1", "node-0"): {ID: "node-1", TypeID: "type-node"},
			project.Key(catalog.ClassKubernetesNode, "spoke-2", "node-0"): {ID: "node-2", TypeID: "type-node"},
		},
		Render: render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := Request{
		JobID:         "job-1",
		DefinitionIDs: []string{m.DefinitionID},
		Clusters:      []scope.Cluster{{Names: []string{"spoke-1", "spoke-2"}}},
		At:            at,
	}
	return eng, req, q
}

func collect(t *testing.T, eng *Engine, req Request) []Outcome {
	t.Helper()
	var outcomes []Outcome
	for o, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		outcomes = append(outcomes, o)
	}
	return outcomes
}
