package rosetta

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

// rangeMatrix is a one-series matrix body for cluster, with the point at index
// skip omitted (pass -1 to keep every point).
func rangeMatrix(cluster string, skip int, start time.Time, step time.Duration, points int) []byte {
	values := make([][2]any, 0, points)
	for i := 0; i < points; i++ {
		if i == skip {
			continue
		}
		t := start.Add(time.Duration(i) * step)
		values = append(values, [2]any{float64(t.UnixMilli()) / 1000, "0.5"})
	}
	body, err := json.Marshal(map[string]any{
		"status": "success",
		"data": map[string]any{
			"resultType": "matrix",
			"result": []any{
				map[string]any{"metric": map[string]string{"cluster": cluster}, "values": values},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return body
}

func rangeEngine(t *testing.T, c *catalog.Catalog, q thanos.Querier) *Engine {
	t.Helper()
	return &Engine{
		Catalog: c,
		Querier: q,
		Resolver: project.StaticResolver{
			project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-1"},
			project.Key(catalog.ClassNodeCluster, "spoke-2"): {ID: "cluster-2"},
		},
		Render: render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
}

func TestEvaluateRangeGrid(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	step := 60 * time.Second
	const points = 5

	render1, err := render.Render(m, scope.Cluster{Name: "spoke-1"}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
	if err != nil {
		t.Fatal(err)
	}
	render2, err := render.Render(m, scope.Cluster{Name: "spoke-2"}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
	if err != nil {
		t.Fatal(err)
	}
	eng := rangeEngine(t, c, thanos.Fixture{
		render1: rangeMatrix("spoke-1", -1, start, step, points),
		render2: rangeMatrix("spoke-2", 2, start, step, points),
	})

	req := request(m.DefinitionID)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	req.Range = &Range{Start: start, End: start.Add((points - 1) * step), Step: step}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 0 {
		t.Fatalf("rejections = %+v", res.Rejections)
	}
	// spoke-1 has every point, spoke-2 misses one.
	if want := 2*points - 1; len(res.Records) != want {
		t.Fatalf("records = %d, want %d", len(res.Records), want)
	}
	// Every record sits exactly on the grid.
	grid := map[int64]bool{}
	for i := 0; i < points; i++ {
		grid[start.Add(time.Duration(i)*step).UnixMilli()] = true
	}
	for _, r := range res.Records {
		if !grid[r.TimeStamp.UnixMilli()] {
			t.Errorf("record timestamp %v is not on the grid", r.TimeStamp)
		}
	}
	// The gap is reported, not zero-filled.
	var gapReported bool
	for _, d := range res.Diagnostics {
		if d.Code == CodeDataUnavailable {
			gapReported = true
		}
	}
	if !gapReported {
		t.Errorf("diagnostics = %+v, want a missing-grid-point note", res.Diagnostics)
	}
}

// A querier that cannot do range reads must be refused, not silently degraded.
func TestEvaluateRangeNeedsRangeQuerier(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	eng := &Engine{
		Catalog:  c,
		Querier:  stubQuerier{},
		Resolver: project.StaticResolver{},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := request(m.DefinitionID)
	req.Range = &Range{Start: time.Unix(0, 0), End: time.Unix(60, 0), Step: time.Second}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeUnsupported {
		t.Fatalf("rejections = %+v, want one UNSUPPORTED", res.Rejections)
	}
}

func TestRangeGridRejectsBadIntervals(t *testing.T) {
	for name, r := range map[string]Range{
		"no step":   {Start: time.Unix(0, 0), End: time.Unix(60, 0)},
		"negative":  {Start: time.Unix(0, 0), End: time.Unix(60, 0), Step: -time.Second},
		"end<start": {Start: time.Unix(60, 0), End: time.Unix(0, 0), Step: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := r.grid(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestRangeGridIsInclusive(t *testing.T) {
	start := time.Unix(100, 0)
	got, err := Range{Start: start, End: start.Add(3 * time.Second), Step: time.Second}.grid()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || !got[0].Equal(start) || !got[3].Equal(start.Add(3*time.Second)) {
		t.Fatalf("grid = %v", got)
	}
}

// The fixture file holds the same shape as rangeMatrix, keyed by the rendered
// query, and is what the offline demo can replay.
func TestRangeFixtureFile(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	step := 60 * time.Second

	f, err := thanos.LoadFixture(filepath.Join("testdata", "range-spoke-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range []string{"spoke-1", "spoke-2"} {
		q, err := render.Render(m, scope.Cluster{Name: cluster}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := f[q]; !ok {
			t.Fatalf("fixture has no entry for %s", q)
		}
	}
	eng := rangeEngine(t, c, f)
	req := request(m.DefinitionID)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	req.Range = &Range{Start: start, End: start.Add(4 * step), Step: step}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 9 {
		t.Fatalf("records = %d, want 9", len(res.Records))
	}
}

// clusterCPU is the NodeCluster cpu measure the range tests use.
func clusterCPU(t *testing.T, c *catalog.Catalog) *catalog.Mapping {
	t.Helper()
	m, ok := c.ByName(catalog.ClassNodeCluster, "clusterCpuUtilization")
	if !ok {
		t.Fatal("no mapping NodeCluster/clusterCpuUtilization")
	}
	return m
}

// errRangeQuerier fails every query.
type errRangeQuerier struct{ err error }

func (e errRangeQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return thanos.Result{}, e.err
}

func (e errRangeQuerier) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (thanos.RangeResult, error) {
	return thanos.RangeResult{}, e.err
}

// emptyMatrix is a valid matrix response with no series.
func emptyMatrix() []byte {
	return []byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`)
}

// offGridMatrix holds a point that no grid step matches.
func offGridMatrix() []byte {
	return []byte(`{"status":"success","data":{"resultType":"matrix","result":[
		{"metric":{"cluster":"spoke-1"},"values":[[1,"0.5"]]}]}}`)
}

func TestEvaluateRangeRejections(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	step := time.Minute

	q, err := render.Render(m, scope.Cluster{Name: "spoke-1"}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
	if err != nil {
		t.Fatal(err)
	}
	twelve := scope.Cluster{Name: "spoke-1"}

	cases := []struct {
		name     string
		querier  thanos.Querier
		clusters []scope.Cluster
		ids      []string
		wantCode Code
	}{
		{"empty scope", thanos.Fixture{}, nil, []string{m.DefinitionID}, CodeEmptyScope},
		{"unknown definition", thanos.Fixture{}, []scope.Cluster{twelve}, []string{"nope"}, CodeUnknownDefinition},
		{"query failed", errRangeQuerier{err: errors.New("boom")}, []scope.Cluster{twelve}, []string{m.DefinitionID}, CodeQueryFailed},
		{"missing fixture", thanos.Fixture{}, []scope.Cluster{twelve}, []string{m.DefinitionID}, CodeQueryFailed},
		{"empty matrix", thanos.Fixture{q: emptyMatrix()}, []scope.Cluster{twelve}, []string{m.DefinitionID}, CodeDataUnavailable},
		{"points off the grid", thanos.Fixture{q: offGridMatrix()}, []scope.Cluster{twelve}, []string{m.DefinitionID}, CodeNoSeriesResolved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &Engine{
				Catalog:  c,
				Querier:  tc.querier,
				Resolver: project.StaticResolver{},
				Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
			}
			req := Request{JobID: "job-1", DefinitionIDs: tc.ids, Clusters: tc.clusters,
				Range: &Range{Start: start, End: start.Add(2 * step), Step: step}}
			res, err := eng.Evaluate(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Rejections) != 1 || res.Rejections[0].Code != tc.wantCode {
				t.Fatalf("rejections = %+v, want one %s", res.Rejections, tc.wantCode)
			}
		})
	}
}

// A range request with an impossible interval is a caller error, not a
// per-mapping rejection.
func TestEvaluateRangeInvalidInterval(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	eng := rangeEngine(t, c, thanos.Fixture{})
	req := request(m.DefinitionID)
	req.Range = &Range{Start: time.Unix(60, 0), End: time.Unix(0, 0), Step: time.Second}
	if _, err := eng.Evaluate(context.Background(), req); err == nil {
		t.Fatal("expected an error")
	}
}

// Two series with the same identity and different values are still ambiguous
// in a range read.
func TestEvaluateRangeAmbiguous(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	q, err := render.Render(m, scope.Cluster{Name: "spoke-1"}, render.Options{SourceBindings: render.LegacyCollectorBindings()})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"status": "success",
		"data": map[string]any{
			"resultType": "matrix",
			"result": []any{
				map[string]any{"metric": map[string]string{"cluster": "spoke-1"}, "values": [][2]any{{float64(start.UnixMilli()) / 1000, "0.5"}}},
				map[string]any{"metric": map[string]string{"cluster": "spoke-1"}, "values": [][2]any{{float64(start.UnixMilli()) / 1000, "0.9"}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng := rangeEngine(t, c, thanos.Fixture{q: body})
	req := request(m.DefinitionID)
	req.Range = &Range{Start: start, End: start, Step: time.Minute}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeAmbiguousSeries {
		t.Fatalf("rejections = %+v, want AMBIGUOUS_SERIES", res.Rejections)
	}
}

// rangeFunc adapts a function to RangeQuerier so a test can act at query time.
type rangeFunc func() ([]thanos.Matrix, error)

func (f rangeFunc) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return thanos.Result{}, errors.New("rangeFunc only supports range reads")
}

func (f rangeFunc) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (thanos.RangeResult, error) {
	m, err := f()
	return thanos.RangeResult{Series: m}, err
}

// errResolver fails every resolution, standing in for an unreachable inventory.
type errResolver struct{ err error }

func (r errResolver) Resolve(context.Context, string, map[string]string) (project.Resource, bool, error) {
	return project.Resource{}, false, r.err
}

// onePointMatrix is a valid matrix with a single sample at ts.
func onePointMatrix(ts time.Time) []thanos.Matrix {
	labels := map[string]string{"cluster": "spoke-1"}
	return []thanos.Matrix{{Labels: labels, Points: []thanos.Sample{{Labels: labels, Value: 0.5, Timestamp: ts}}}}
}

// A mapping that cannot render is a per-mapping rejection in a range read,
// just as it is for an instant read.
func TestEvaluateRangeRenderError(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	m.Disabled = "disabled for the test"
	defer func() { m.Disabled = "" }()

	start := time.Unix(1796072400, 0).UTC()
	eng := rangeEngine(t, c, rangeFunc(func() ([]thanos.Matrix, error) { return onePointMatrix(start), nil }))
	req := request(m.DefinitionID)
	req.Range = &Range{Start: start, End: start, Step: time.Minute}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeDisabled {
		t.Fatalf("rejections = %+v, want one DISABLED", res.Rejections)
	}
}

func TestEvaluateRangeResolverError(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	eng := &Engine{
		Catalog:  c,
		Querier:  rangeFunc(func() ([]thanos.Matrix, error) { return onePointMatrix(start), nil }),
		Resolver: errResolver{err: errors.New("inventory down")},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := request(m.DefinitionID)
	req.Range = &Range{Start: start, End: start, Step: time.Minute}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeResolverFailed {
		t.Fatalf("rejections = %+v, want one RESOLVER_FAILED", res.Rejections)
	}
}

// A series whose identity matches no inventory resource is recorded as a
// diagnostic, and the mapping is rejected only because nothing resolved.
func TestEvaluateRangeUnresolvedIdentity(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	eng := &Engine{
		Catalog:  c,
		Querier:  rangeFunc(func() ([]thanos.Matrix, error) { return onePointMatrix(start), nil }),
		Resolver: project.StaticResolver{},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := request(m.DefinitionID)
	req.Range = &Range{Start: start, End: start, Step: time.Minute}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var noted bool
	for _, d := range res.Diagnostics {
		if d.Code == CodeUnresolvedIdentity {
			noted = true
		}
	}
	if !noted {
		t.Errorf("diagnostics = %+v, want UNRESOLVED_IDENTITY", res.Diagnostics)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeNoSeriesResolved {
		t.Fatalf("rejections = %+v, want one NO_SERIES_RESOLVED", res.Rejections)
	}
}

// A value outside its unit's plausible range is flagged and still reported.
func TestEvaluateRangeOutOfRangeDiagnostic(t *testing.T) {
	c := defaultCatalog(t)
	m, ok := c.ByName(catalog.ClassKubernetesNode, "cpuUtilization")
	if !ok {
		t.Fatal("no mapping KubernetesNode/cpuUtilization")
	}
	start := time.Unix(1796072400, 0).UTC()
	labels := map[string]string{"cluster": "spoke-1", "instance": "master-0.spoke-1.example.com"}
	eng := &Engine{
		Catalog: c,
		Querier: rangeFunc(func() ([]thanos.Matrix, error) {
			return []thanos.Matrix{{Labels: labels, Points: []thanos.Sample{{Labels: labels, Value: 500, Timestamp: start}}}}, nil
		}),
		Resolver: resolver(),
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := request(m.DefinitionID)
	req.Range = &Range{Start: start, End: start, Step: time.Minute}
	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 || !res.Records[0].IsSuspect {
		t.Fatalf("records = %+v, want one suspect record", res.Records)
	}
	var noted bool
	for _, d := range res.Diagnostics {
		if d.Code == Code("VALUE_OUT_OF_UNIT_RANGE") {
			noted = true
		}
	}
	if !noted {
		t.Errorf("diagnostics = %+v, want VALUE_OUT_OF_UNIT_RANGE", res.Diagnostics)
	}
}

// Cancelling during a query surfaces the context error.
func TestEvaluateRangeCancelledDuringQuery(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	eng := rangeEngine(t, c, rangeFunc(func() ([]thanos.Matrix, error) {
		cancel()
		return nil, errors.New("boom")
	}))
	req := request(m.DefinitionID)
	req.Range = &Range{Start: time.Unix(1796072400, 0), End: time.Unix(1796072400, 0), Step: time.Minute}
	if _, err := eng.Evaluate(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// A cancellation that lands between clusters stops the walk before the next
// query.
func TestEvaluateRangeCancelledBetweenClusters(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	ctx, cancel := context.WithCancel(context.Background())
	eng := rangeEngine(t, c, rangeFunc(func() ([]thanos.Matrix, error) {
		cancel()
		return onePointMatrix(start), nil
	}))
	req := request(m.DefinitionID)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	req.Range = &Range{Start: start, End: start, Step: time.Minute}

	outcomes := 0
	var streamErr error
	for _, err := range eng.EvaluateStream(ctx, req) {
		if err != nil {
			streamErr = err
			break
		}
		outcomes++
	}
	if outcomes != 1 {
		t.Errorf("outcomes = %d, want only the first cluster", outcomes)
	}
	if !errors.Is(streamErr, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", streamErr)
	}
}

// An unknown definition is streamed in range mode as well, in request order.
func TestEvaluateRangeUnknownDefinitionThenMapping(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	eng := rangeEngine(t, c, rangeFunc(func() ([]thanos.Matrix, error) { return onePointMatrix(start), nil }))
	req := Request{DefinitionIDs: []string{"nope", m.DefinitionID}, Clusters: []scope.Cluster{{Name: "spoke-1"}},
		Range: &Range{Start: start, End: start, Step: time.Minute}}

	var codes []Code
	for o, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Rejections) > 0 {
			codes = append(codes, o.Rejections[0].Code)
		}
	}
	if len(codes) != 1 || codes[0] != CodeUnknownDefinition {
		t.Fatalf("rejections = %v, want one UNKNOWN_DEFINITION", codes)
	}
}

// Breaking out on the first unknown definition stops the range stream there.
func TestEvaluateRangeStreamStopsOnUnknownDefinition(t *testing.T) {
	c := defaultCatalog(t)
	eng := rangeEngine(t, c, thanos.Fixture{})
	req := Request{DefinitionIDs: []string{"nope", "also-nope"}, Clusters: []scope.Cluster{{Name: "spoke-1"}},
		Range: &Range{Start: time.Unix(0, 0), End: time.Unix(0, 0), Step: time.Minute}}

	seen := 0
	for _, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		seen++
		break
	}
	if seen != 1 {
		t.Errorf("outcomes = %d, want 1", seen)
	}
}

// Breaking out of a range stream stops it after the first outcome.
func TestEvaluateRangeStreamStopsEarly(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()
	eng := rangeEngine(t, c, rangeFunc(func() ([]thanos.Matrix, error) { return onePointMatrix(start), nil }))
	req := request(m.DefinitionID)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	req.Range = &Range{Start: start, End: start, Step: time.Minute}

	seen := 0
	for _, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		seen++
		break
	}
	if seen != 1 {
		t.Errorf("outcomes = %d, want 1", seen)
	}
}

// Breaking out of an empty-scope stream stops after the first definition.
func TestEvaluateStreamEmptyScopeStopsEarly(t *testing.T) {
	c := defaultCatalog(t)
	eng := engine(t, c)
	req := Request{DefinitionIDs: []string{"a", "b"}}
	seen := 0
	for _, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		seen++
		break
	}
	if seen != 1 {
		t.Errorf("outcomes = %d, want 1", seen)
	}
}

// A range request streams one Outcome per (mapping, cluster), with the same
// records Evaluate returns.
func TestEvaluateRangeStreamMatchesEvaluate(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	f, err := thanos.LoadFixture(filepath.Join("testdata", "range-spoke-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	eng := rangeEngine(t, c, f)
	start := time.Unix(1796072400, 0).UTC()
	req := request(m.DefinitionID)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	req.Range = &Range{Start: start, End: start.Add(4 * time.Minute), Step: time.Minute}

	want, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	got, outcomes, err := drain(t, eng.EvaluateStream(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stream differs from Evaluate:\nstream: %+v\nevaluate: %+v", got, want)
	}
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want one per cluster", len(outcomes))
	}
	if len(outcomes[0].Records)+len(outcomes[1].Records) != 9 {
		t.Errorf("records = %d, want 9", len(outcomes[0].Records)+len(outcomes[1].Records))
	}
}

// rangeResultFunc adapts a function returning a full RangeResult, so a test
// can return warnings alongside (or instead of) series.
type rangeResultFunc func() (thanos.RangeResult, error)

func (f rangeResultFunc) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return thanos.Result{}, errors.New("rangeResultFunc only supports range reads")
}

func (f rangeResultFunc) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (thanos.RangeResult, error) {
	return f()
}

// Warnings returned with a range response (for example a partial response)
// surface as QUERY_WARNING diagnostics, whether or not series came back.
func TestEvaluateRangeQueryWarning(t *testing.T) {
	c := defaultCatalog(t)
	m := clusterCPU(t, c)
	start := time.Unix(1796072400, 0).UTC()

	for _, tc := range []struct {
		name       string
		series     []thanos.Matrix
		wantRecs   int
		wantReject Code
	}{
		{name: "with series", series: onePointMatrix(start), wantRecs: 1},
		{name: "no series", series: nil, wantReject: CodeDataUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := rangeEngine(t, c, rangeResultFunc(func() (thanos.RangeResult, error) {
				return thanos.RangeResult{Series: tc.series, Warnings: []string{"store unavailable"}}, nil
			}))
			req := request(m.DefinitionID)
			req.Range = &Range{Start: start, End: start, Step: time.Minute}
			res, err := eng.Evaluate(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			var warned bool
			for _, d := range res.Diagnostics {
				if d.Code == CodeQueryWarning && d.Detail == "store unavailable" {
					warned = true
				}
			}
			if !warned {
				t.Errorf("diagnostics = %+v, want QUERY_WARNING", res.Diagnostics)
			}
			if len(res.Records) != tc.wantRecs {
				t.Errorf("records = %d, want %d", len(res.Records), tc.wantRecs)
			}
			if tc.wantReject != "" && (len(res.Rejections) != 1 || res.Rejections[0].Code != tc.wantReject) {
				t.Errorf("rejections = %+v, want one %s", res.Rejections, tc.wantReject)
			}
		})
	}
}
