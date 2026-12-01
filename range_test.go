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

func (e errRangeQuerier) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) ([]thanos.Matrix, error) {
	return nil, e.err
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
