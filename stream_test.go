package rosetta

import (
	"context"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
)

// drain merges a stream the way Evaluate does.
func drain(t *testing.T, seq func(yield func(Outcome, error) bool)) (Result, []Outcome, error) {
	t.Helper()
	var (
		res      Result
		outcomes []Outcome
	)
	for o, err := range seq {
		if err != nil {
			return res, outcomes, err
		}
		outcomes = append(outcomes, o)
		res.Rejections = append(res.Rejections, o.Rejections...)
		res.Diagnostics = append(res.Diagnostics, o.Diagnostics...)
		res.Records = append(res.Records, o.Records...)
	}
	return res, outcomes, nil
}

func TestEvaluateStreamMatchesEvaluate(t *testing.T) {
	c := defaultCatalog(t)
	var ids []string
	for _, m := range tier0 {
		ids = append(ids, id(t, c, m.class, m.name))
	}
	ids = append(ids, "not-a-definition")

	req := request(ids...)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	eng := engine(t, c)

	want, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	got, outcomes, err := drain(t, eng.EvaluateStream(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stream result differs from Evaluate:\nstream: %+v\nevaluate: %+v", got, want)
	}
	// Order is mapping order, then cluster order. An unknown definition
	// yields one outcome, not one per cluster.
	i := 0
	for _, defID := range ids {
		if defID == "not-a-definition" {
			if outcomes[i].DefinitionID != defID || outcomes[i].Cluster != "" {
				t.Fatalf("outcome %d = %+v, want the unknown-definition rejection", i, outcomes[i])
			}
			i++
			continue
		}
		for _, cl := range req.Clusters {
			if outcomes[i].Cluster != cl.Name || outcomes[i].DefinitionID != defID {
				t.Fatalf("outcome %d = %+v, want %s on %s", i, outcomes[i], defID, cl.Name)
			}
			i++
		}
	}
	if i != len(outcomes) {
		t.Fatalf("outcomes = %d, want %d", len(outcomes), i)
	}
}

// Stopping early must not hang waiting for the rest of the request.
func TestEvaluateStreamStopsEarly(t *testing.T) {
	c := defaultCatalog(t)
	var ids []string
	for _, m := range c.Mappings {
		if len(ids) == 40 {
			break
		}
		ids = append(ids, m.DefinitionID)
	}
	q := &countingQuerier{}
	eng := concurrencyEngine(t, c, q, 4)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for o, err := range eng.EvaluateStream(context.Background(), request(ids...)) {
			_ = o
			_ = err
			break // one outcome is enough
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not stop after the caller broke out")
	}
}

// Two mappings that render identical PromQL must share one query.
func TestEvaluateStreamDedupesQueries(t *testing.T) {
	cat := sharedQueryCatalog(t)
	q := &countingQuerier{}
	eng := &Engine{
		Catalog:  cat,
		Querier:  q,
		Resolver: resolverForCluster(),
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	_, outcomes, err := drain(t, eng.EvaluateStream(context.Background(), Request{
		JobID:         "job-1",
		DefinitionIDs: []string{"d1", "d2"},
		Clusters:      []scope.Cluster{{Name: "spoke-1"}},
		At:            time.Unix(1796072497, 0),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := q.calls.Load(); got != 1 {
		t.Errorf("queries = %d, want 1 (shared)", got)
	}
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %d, want 2", len(outcomes))
	}
	for _, o := range outcomes {
		if len(o.Records) != 1 {
			t.Errorf("%s: records = %d, want 1", o.Name, len(o.Records))
		}
	}
}

// The same PromQL on different clusters is still two queries.
func TestEvaluateStreamDedupeIsPerCluster(t *testing.T) {
	cat := sharedQueryCatalog(t)
	q := &countingQuerier{}
	eng := &Engine{
		Catalog:  cat,
		Querier:  q,
		Resolver: resolverForCluster(),
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	_, _, err := drain(t, eng.EvaluateStream(context.Background(), Request{
		JobID:         "job-1",
		DefinitionIDs: []string{"d1"},
		Clusters:      []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}},
		At:            time.Unix(1796072497, 0),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := q.calls.Load(); got != 2 {
		t.Errorf("queries = %d, want 2", got)
	}
}

func TestEvaluateStreamCancellation(t *testing.T) {
	c := defaultCatalog(t)
	measure := id(t, c, catalog.ClassNodeCluster, "clusterCpuUtilization")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := concurrencyEngine(t, c, &countingQuerier{}, 4)

	var first bool
	var gotErr error
	for o, err := range eng.EvaluateStream(ctx, request(measure, measure, measure, measure)) {
		if !first {
			first = true
			cancel()
			continue
		}
		if err != nil {
			gotErr = err
			break
		}
		_ = o
	}
	if gotErr == nil {
		t.Fatal("expected the cancelled stream to report an error")
	}
}

func TestEvaluateStreamDeterministicOrder(t *testing.T) {
	c := defaultCatalog(t)
	var ids []string
	for _, m := range tier0 {
		ids = append(ids, id(t, c, m.class, m.name))
	}
	req := request(ids...)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}

	seq := func(parallel int) []string {
		eng := concurrencyEngine(t, c, &countingQuerier{}, parallel)
		_, outcomes, err := drain(t, eng.EvaluateStream(context.Background(), req))
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, o := range outcomes {
			keys = append(keys, o.Name+"|"+o.Cluster)
		}
		return keys
	}
	if slow, fast := seq(1), seq(4); !reflect.DeepEqual(slow, fast) {
		t.Errorf("outcome order changed with Concurrency:\n1: %v\n4: %v", slow, fast)
	}
}

// resolverForCluster resolves the two clusters the stream tests use.
func resolverForCluster() project.StaticResolver {
	return project.StaticResolver{
		project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-1"},
		project.Key(catalog.ClassNodeCluster, "spoke-2"): {ID: "cluster-2"},
	}
}

// sharedQueryCatalog has two mappings whose templates render to the same
// query on the same cluster.
func sharedQueryCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	fsys := fstest.MapFS{
		"prometheus-mappings.json": {Data: []byte(`{"mappings":[
			{"performanceMeasureDefinitionId":"d1","measurementName":"a","measureObjectClass":"NodeCluster","promql":"up{${scope}}","resourceIdentityLabels":["cluster"]},
			{"performanceMeasureDefinitionId":"d2","measurementName":"b","measureObjectClass":"NodeCluster","promql":"up{${scope}}","resourceIdentityLabels":["cluster"]}]}`)},
		"cluster-resource.json": {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
		"node-cluster.json":     {Data: []byte(`{"performanceMeasureDefinitions":[{"performanceMeasureDefinitionId":"d1","measurementName":"a"},{"performanceMeasureDefinitionId":"d2","measurementName":"b"}]}`)},
		"physical-server.json":  {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
	}
	c, err := catalog.LoadFS(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
