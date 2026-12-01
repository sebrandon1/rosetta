package rosetta

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

// countingQuerier records how many queries run at once and answers with a
// fixed sample so every mapping projects to a record.
type countingQuerier struct {
	inFlight atomic.Int64
	maxSeen  atomic.Int64
}

func (q *countingQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	now := q.inFlight.Add(1)
	defer q.inFlight.Add(-1)
	for {
		seen := q.maxSeen.Load()
		if now <= seen || q.maxSeen.CompareAndSwap(seen, now) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	return thanos.Result{Samples: []thanos.Sample{clusterSample}}, nil
}

func concurrencyEngine(t *testing.T, c *catalog.Catalog, q *countingQuerier, n int) *Engine {
	t.Helper()
	return &Engine{
		Catalog:     c,
		Querier:     q,
		Resolver:    project.StaticResolver{project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-1"}},
		Render:      render.Options{SourceBindings: render.LegacyCollectorBindings()},
		Concurrency: n,
	}
}

func TestEvaluateConcurrencyBound(t *testing.T) {
	c := defaultCatalog(t)
	measure := id(t, c, catalog.ClassNodeCluster, "clusterCpuUtilization")

	const tasks = 40
	ids := make([]string, tasks)
	for i := range ids {
		ids[i] = measure
	}

	q := &countingQuerier{}
	eng := concurrencyEngine(t, c, q, 4)
	res, err := eng.Evaluate(context.Background(), request(ids...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != tasks {
		t.Fatalf("records = %d, want %d", len(res.Records), tasks)
	}
	if seen := q.maxSeen.Load(); seen > 4 || seen < 2 {
		t.Errorf("max in-flight queries = %d, want between 2 and 4", seen)
	}
}

// Concurrent evaluation must produce the same output as sequential.
func TestEvaluateConcurrencyMatchesSequential(t *testing.T) {
	c := defaultCatalog(t)
	ids := []string{
		id(t, c, catalog.ClassNodeCluster, "clusterCpuUtilization"),
		id(t, c, catalog.ClassNodeCluster, "clusterCpuCapacityCores"),
		"not-a-definition",
		id(t, c, catalog.ClassKubernetesNode, "numCpu"),
	}
	req := request(ids...)
	req.Clusters = []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}

	sequential, err := concurrencyEngine(t, c, &countingQuerier{}, 1).Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	concurrent, err := concurrencyEngine(t, c, &countingQuerier{}, 4).Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sequential, concurrent) {
		t.Errorf("concurrent result differs from sequential:\nsequential: %+v\nconcurrent: %+v", sequential, concurrent)
	}
	if len(sequential.Rejections) == 0 {
		t.Error("expected at least the unknown-definition rejection")
	}
}

// With the concurrent path, a cancelled context must abort and return the
// context error rather than a partial success.
func TestEvaluateConcurrencyCancelled(t *testing.T) {
	c := defaultCatalog(t)
	measure := id(t, c, catalog.ClassNodeCluster, "clusterCpuUtilization")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	eng := concurrencyEngine(t, c, &countingQuerier{}, 4)
	if _, err := eng.Evaluate(ctx, request(measure, measure)); err == nil {
		t.Fatal("expected a context error")
	}
}
