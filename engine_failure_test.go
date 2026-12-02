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
)

// stubQuerier returns a fixed result or error for every query.
type stubQuerier struct {
	res thanos.Result
	err error
}

func (s stubQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return s.res, s.err
}

type erroringResolver struct{}

func (erroringResolver) Resolve(context.Context, string, map[string]string) (project.Resource, bool, error) {
	return project.Resource{}, false, errors.New("inventory down")
}

var clusterSample = thanos.Sample{Labels: map[string]string{"cluster": "spoke-1"}, Value: 0.5, Timestamp: time.Unix(1, 0)}

func TestEvaluateFailurePaths(t *testing.T) {
	c := defaultCatalog(t)
	m, _ := c.ByName(catalog.ClassNodeCluster, "clusterCpuUtilization")
	good := project.StaticResolver{project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-1"}}

	cases := []struct {
		name     string
		querier  thanos.Querier
		resolver project.Resolver
		cluster  string
		wantCode Code
		wantDiag Code
	}{
		{"query error", stubQuerier{err: errors.New("boom")}, good, "spoke-1", CodeQueryFailed, ""},
		{"all values non-finite", stubQuerier{res: thanos.Result{Samples: []thanos.Sample{{Labels: clusterSample.Labels, Value: nan()}}}}, good, "spoke-1", CodeDataUnavailable, "NON_FINITE_VALUE"},
		{"resolver error", stubQuerier{res: thanos.Result{Samples: []thanos.Sample{clusterSample}}}, erroringResolver{}, "spoke-1", CodeResolverFailed, ""},
		{"blank cluster name", stubQuerier{}, good, "", CodeEmptyScope, ""},
		// The URL is unreachable, so the expected rejection proves the bad
		// resolution is caught before any request is sent.
		{"invalid resolution", &thanos.Client{BaseURL: "http://127.0.0.1:1", MaxSourceResolution: "1d"}, good, "spoke-1", CodeQueryFailed, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{Catalog: c, Querier: tc.querier, Resolver: tc.resolver, Render: render.Options{SourceBindings: render.LegacyCollectorBindings()}}
			req := request(m.DefinitionID)
			req.Clusters = []scope.Cluster{{Name: tc.cluster}}
			res, err := e.Evaluate(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Records) != 0 || len(res.Rejections) != 1 || res.Rejections[0].Code != tc.wantCode {
				t.Fatalf("records=%d rejections=%+v, want one %s", len(res.Records), res.Rejections, tc.wantCode)
			}
			if tc.name == "invalid resolution" && !strings.Contains(res.Rejections[0].Detail, "invalid max_source_resolution") {
				t.Errorf("detail = %q, want the resolution error", res.Rejections[0].Detail)
			}
			if tc.wantDiag != "" && (len(res.Diagnostics) == 0 || res.Diagnostics[0].Code != tc.wantDiag) {
				t.Errorf("diagnostics = %+v, want %s", res.Diagnostics, tc.wantDiag)
			}
		})
	}
}

func TestEvaluateSurfacesQueryWarnings(t *testing.T) {
	c := defaultCatalog(t)
	m, _ := c.ByName(catalog.ClassNodeCluster, "clusterCpuUtilization")
	e := &Engine{
		Catalog:  c,
		Querier:  stubQuerier{res: thanos.Result{Samples: []thanos.Sample{clusterSample}, Warnings: []string{"store slow"}}},
		Resolver: project.StaticResolver{project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-1"}},
	}
	res, err := e.Evaluate(context.Background(), request(m.DefinitionID))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 {
		t.Fatalf("records = %d, want 1", len(res.Records))
	}
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != CodeQueryWarning || res.Diagnostics[0].Detail != "store slow" {
		t.Errorf("diagnostics = %+v", res.Diagnostics)
	}
}

// A querier that fails because the context was cancelled mid-query must stop
// the evaluation, not be recorded as a per-mapping QUERY_FAILED.
func TestEvaluateCancelledDuringQuery(t *testing.T) {
	c := defaultCatalog(t)
	m, _ := c.ByName(catalog.ClassNodeCluster, "clusterCpuUtilization")
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{Catalog: c, Querier: cancellingQuerier{cancel}, Resolver: project.StaticResolver{}}
	if _, err := e.Evaluate(ctx, request(m.DefinitionID)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

type cancellingQuerier struct{ cancel context.CancelFunc }

func (q cancellingQuerier) Query(ctx context.Context, _ string, _ time.Time) (thanos.Result, error) {
	q.cancel()
	return thanos.Result{}, ctx.Err()
}

// An Engine that is missing a collaborator must say which field is missing
// instead of panicking halfway through an evaluation.
func TestEvaluateIncompleteEngine(t *testing.T) {
	c := defaultCatalog(t)
	good := project.StaticResolver{}

	cases := []struct {
		name  string
		eng   *Engine
		field string
	}{
		{"nil catalog", &Engine{Querier: stubQuerier{}, Resolver: good}, "Catalog"},
		{"nil querier", &Engine{Catalog: c, Resolver: good}, "Querier"},
		{"nil resolver", &Engine{Catalog: c, Querier: stubQuerier{}}, "Resolver"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.eng.Evaluate(context.Background(), Request{DefinitionIDs: []string{"x"}})
			if !errors.Is(err, ErrIncompleteEngine) {
				t.Fatalf("err = %v, want ErrIncompleteEngine", err)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("err = %v, want it to name %s", err, tc.field)
			}
			if len(res.Records) != 0 || len(res.Rejections) != 0 || len(res.Diagnostics) != 0 {
				t.Errorf("result = %+v, want zero value", res)
			}
		})
	}
}
