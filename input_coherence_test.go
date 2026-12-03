package rosetta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
	"github.com/sebrandon1/rosetta/validate"
)

// skewQuerier answers instant queries with one sample and range queries with
// the latest time configured for the metric named in the query.
type skewQuerier struct {
	instant  thanos.Result
	latest   map[string]time.Time
	calls    int
	rangeErr error
}

func (q *skewQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return q.instant, nil
}

func (q *skewQuerier) QueryRange(_ context.Context, query string, _, _ time.Time, _ time.Duration) (thanos.RangeResult, error) {
	if q.rangeErr != nil {
		return thanos.RangeResult{}, q.rangeErr
	}
	q.calls++
	for metric, at := range q.latest {
		if strings.Contains(query, `"`+metric+`"`) {
			return thanos.RangeResult{Series: []thanos.Matrix{{
				Labels: map[string]string{"cluster": "spoke-1"},
				Points: []thanos.Sample{{Timestamp: at}},
			}}}, nil
		}
	}
	return thanos.RangeResult{}, nil
}

func TestInputTimeSkewDiagnostic(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	q.latest["node_filesystem_size_bytes"] = at.Add(10 * time.Minute)

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !hasInputTimeSkew(res.Diagnostics) {
		t.Fatalf("diagnostics = %+v, want %s", res.Diagnostics, CodeInputTimeSkew)
	}
	if len(res.Records) != 1 {
		t.Errorf("records = %d, want 1 without SkipIncoherentInputs", len(res.Records))
	}
	if q.calls != 2 {
		t.Errorf("range calls = %d, want one per source metric", q.calls)
	}
}

func TestSkipIncoherentInputs(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	q.latest["node_filesystem_size_bytes"] = at.Add(10 * time.Minute)
	eng.SkipIncoherentInputs = true

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 0 {
		t.Errorf("records = %d, want none", len(res.Records))
	}
	if !hasInputTimeSkew(res.Diagnostics) {
		t.Errorf("diagnostics = %+v, want %s", res.Diagnostics, CodeInputTimeSkew)
	}
}

func TestInputSkewWithinTolerance(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	q.latest["node_filesystem_size_bytes"] = at.Add(2 * time.Minute)

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if hasInputTimeSkew(res.Diagnostics) {
		t.Errorf("diagnostics = %+v, want none within tolerance", res.Diagnostics)
	}
	if len(res.Records) != 1 {
		t.Errorf("records = %d, want 1", len(res.Records))
	}
}

func TestInputSkewNeedsTwoSources(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	q.latest["node_filesystem_size_bytes"] = at.Add(10 * time.Minute)
	m, _ := eng.Catalog.ByID(req.DefinitionIDs[0])
	m.SourceMetrics = m.SourceMetrics[:1]

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if q.calls != 0 {
		t.Errorf("range calls = %d, want none for a single-input mapping", q.calls)
	}
	if hasInputTimeSkew(res.Diagnostics) {
		t.Errorf("diagnostics = %+v, want none", res.Diagnostics)
	}
}

func TestInputSkewMissingSourceData(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	delete(q.latest, "node_filesystem_size_bytes")

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if hasInputTimeSkew(res.Diagnostics) {
		t.Errorf("diagnostics = %+v, want none when an input has no samples", res.Diagnostics)
	}
}

func TestInputSkewRangeError(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, req, q := coherenceEngine(t, at)
	q.rangeErr = errors.New("range down")

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if hasInputTimeSkew(res.Diagnostics) {
		t.Errorf("diagnostics = %+v, want none on a range error", res.Diagnostics)
	}
	if len(res.Records) != 1 {
		t.Errorf("records = %d, want 1", len(res.Records))
	}
}

func TestSkewToleranceDefault(t *testing.T) {
	if got := (validate.Options{}).SkewTolerance(); got != validate.DefaultSampleSkewTolerance {
		t.Errorf("default tolerance = %v, want %v", got, validate.DefaultSampleSkewTolerance)
	}
	if got := (validate.Options{SampleSkewTolerance: time.Minute}).SkewTolerance(); got != time.Minute {
		t.Errorf("configured tolerance = %v, want 1m", got)
	}
}

func coherenceEngine(t *testing.T, at time.Time) (*Engine, Request, *skewQuerier) {
	t.Helper()
	c := defaultCatalog(t)
	m, ok := c.ByName(catalog.ClassKubernetesNode, "filesystemUtilization")
	if !ok {
		t.Fatal("filesystemUtilization not found")
	}
	m.PromQL = `metric{${scope}}`
	m.IdentityLabels = []string{"cluster", "instance"}
	m.SourceChannel = render.ChannelPlatformAllowlist
	m.SourceScopeRequirement = nil
	m.SumBy = nil

	labels := map[string]string{"cluster": "spoke-1", "instance": "node-0"}
	q := &skewQuerier{
		instant: thanos.Result{Samples: []thanos.Sample{{Labels: labels, Value: 42, Timestamp: at}}},
		latest: map[string]time.Time{
			"node_filesystem_avail_bytes": at.Add(-time.Minute),
			"node_filesystem_size_bytes":  at.Add(-time.Minute),
		},
	}
	eng := &Engine{
		Catalog:              c,
		Querier:              q,
		Resolver:             project.StaticResolver{project.Key(catalog.ClassKubernetesNode, "spoke-1", "node-0"): {ID: "node-0", TypeID: "type-node"}},
		Render:               render.Options{SourceBindings: render.LegacyCollectorBindings()},
		CheckSampleCoherence: true,
		Units:                validate.Options{SampleSkewTolerance: 5 * time.Minute},
	}
	req := Request{
		JobID:         "job-1",
		DefinitionIDs: []string{m.DefinitionID},
		Clusters:      []scope.Cluster{{Name: "spoke-1"}},
		At:            at,
	}
	return eng, req, q
}

func hasInputTimeSkew(diagnostics []Diagnostic) bool {
	for _, d := range diagnostics {
		if d.Code == CodeInputTimeSkew {
			return true
		}
	}
	return false
}
