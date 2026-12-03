package rosetta

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

var (
	presenceName    = regexp.MustCompile(`__name__="([^"]+)"`)
	presenceCluster = regexp.MustCompile(`cluster=~?"([^"]+)"`)
)

// presenceQuerier answers presence queries from a table of metric name to the
// clusters that have it, and records every query it receives.
type presenceQuerier struct {
	series map[string][]string // metric -> clusters with series
	fail   map[string]bool     // metric -> query fails

	mu      sync.Mutex
	queries []string
}

func (q *presenceQuerier) Query(ctx context.Context, promql string, _ time.Time) (thanos.Result, error) {
	if err := ctx.Err(); err != nil {
		return thanos.Result{}, err
	}
	q.mu.Lock()
	q.queries = append(q.queries, promql)
	q.mu.Unlock()
	name := presenceName.FindStringSubmatch(promql)[1]
	if q.fail[name] {
		return thanos.Result{}, fmt.Errorf("%w: boom", thanos.ErrQuery)
	}
	asked := strings.Split(strings.ReplaceAll(presenceCluster.FindStringSubmatch(promql)[1], `\\`, ""), "|")
	var res thanos.Result
	for _, c := range q.series[name] {
		if slices.Contains(asked, c) {
			res.Samples = append(res.Samples, thanos.Sample{Labels: map[string]string{"cluster": c}, Value: 1})
		}
	}
	return res, nil
}

// presenceCatalog is a hand-built catalog covering each presence outcome.
func presenceCatalog() *catalog.Catalog {
	return &catalog.Catalog{Mappings: []*catalog.Mapping{
		{DefinitionID: "both", Name: "both", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a", "b"}, PromQL: "a{${scope}} / b{${scope}}"},
		{DefinitionID: "only-a", Name: "onlyA", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a"}, PromQL: "a{${scope}}"},
		{DefinitionID: "missing", Name: "missing", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a", "c"}, PromQL: "a{${scope}} + c{${scope}}"},
		{DefinitionID: "disabled", Name: "disabled", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a"}, PromQL: "a{${scope}}", Disabled: "test"},
		{DefinitionID: "uwl", Name: "uwl", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a"}, PromQL: "a{${scope}${sourceScope}}",
			SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: render.ChannelUserWorkload}},
		{DefinitionID: "no-sources", Name: "noSources", Class: catalog.ClassNodeCluster, PromQL: "vector(1)"},
		{DefinitionID: "broken", Name: "broken", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"a", "f"}, PromQL: "f{${scope}}"},
	}}
}

func byDefinition(r PresenceReport) map[string]MeasurePresence {
	out := map[string]MeasurePresence{}
	for _, m := range r.Measures {
		out[m.DefinitionID] = m
	}
	return out
}

func TestCheckPresenceOutcomes(t *testing.T) {
	q := &presenceQuerier{
		series: map[string][]string{"a": {"spoke-1", "spoke-2"}, "b": {"spoke-1"}},
		fail:   map[string]bool{"f": true},
	}
	eng := &Engine{Catalog: presenceCatalog(), Querier: q, Render: render.Options{SourceBindings: render.LegacyCollectorBindings()}}
	clusters := []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}
	report, err := eng.CheckPresence(context.Background(), clusters, time.Unix(0, 0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if report.Lookback != 15*time.Minute {
		t.Errorf("Lookback = %v, want 15m (3 x default forward interval)", report.Lookback)
	}
	got := byDefinition(report)
	cases := []struct {
		id       string
		status   PresenceStatus
		reason   Code
		clusters map[string]bool
		missing  []string
	}{
		{"both", PresencePresent, "", map[string]bool{"spoke-1": true, "spoke-2": false}, []string{"b"}},
		{"only-a", PresencePresent, "", map[string]bool{"spoke-1": true, "spoke-2": true}, nil},
		{"missing", PresenceAbsent, "", map[string]bool{"spoke-1": false, "spoke-2": false}, []string{"c"}},
		{"disabled", PresenceNotRunnable, CodeDisabled, nil, nil},
		{"uwl", PresenceNotRunnable, CodeUnresolvedBinding, nil, nil},
		{"no-sources", PresenceNotRunnable, CodeUnsupported, nil, nil},
		{"broken", PresenceQueryFailed, "", nil, nil},
	}
	for _, tc := range cases {
		m := got[tc.id]
		if m.Status != tc.status || m.Reason != tc.reason {
			t.Errorf("%s: status %s/%s, want %s/%s (%s)", tc.id, m.Status, m.Reason, tc.status, tc.reason, m.Detail)
		}
		if fmt.Sprint(m.Clusters) != fmt.Sprint(tc.clusters) {
			t.Errorf("%s: clusters %v, want %v", tc.id, m.Clusters, tc.clusters)
		}
		if !slices.Equal(m.MissingSources, tc.missing) {
			t.Errorf("%s: missing %v, want %v", tc.id, m.MissingSources, tc.missing)
		}
	}
	if d := got["broken"].Detail; !strings.Contains(d, "boom") {
		t.Errorf("broken: detail %q does not carry the query error", d)
	}
	if want := map[PresenceStatus]int{PresencePresent: 2, PresenceAbsent: 1, PresenceNotRunnable: 3, PresenceQueryFailed: 1}; fmt.Sprint(report.Counts()) != fmt.Sprint(want) {
		t.Errorf("Counts = %v, want %v", report.Counts(), want)
	}
	// a, b, c and f are each queried once for the single batch.
	if len(q.queries) != 4 {
		t.Errorf("queries = %d, want 4: %v", len(q.queries), q.queries)
	}
}

func TestCheckPresenceQueryShape(t *testing.T) {
	q := &presenceQuerier{series: map[string][]string{}}
	c := &catalog.Catalog{Mappings: []*catalog.Mapping{
		{DefinitionID: "m", Name: "m", Class: catalog.ClassNodeCluster, SourceMetrics: []string{"x:y:sum"}, PromQL: "x:y:sum{${scope}${sourceScope}}",
			SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: render.ChannelUserWorkload}},
	}}
	opts := render.Options{
		ForwardInterval: time.Minute,
		SourceBindings:  render.MCOABindings(render.SourceBinding{}, render.SourceBinding{Matchers: map[string]string{"channel": "uwl"}}),
	}
	eng := &Engine{Catalog: c, Querier: q, Render: opts}
	if _, err := eng.CheckPresence(context.Background(), []scope.Cluster{{Name: "a.b"}, {Name: "c"}, {Name: "a.b"}}, time.Unix(0, 0), 0); err != nil {
		t.Fatal(err)
	}
	want := `count by (cluster) (last_over_time({__name__="x:y:sum",channel="uwl",cluster=~"a\\.b|c"}[3m]))`
	if len(q.queries) != 1 || q.queries[0] != want {
		t.Errorf("queries = %q, want [%q]", q.queries, want)
	}

	q.queries = nil
	if _, err := eng.CheckPresence(context.Background(), []scope.Cluster{{Name: "only"}}, time.Unix(0, 0), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	want = `count by (cluster) (last_over_time({__name__="x:y:sum",channel="uwl",cluster="only"}[10m]))`
	if len(q.queries) != 1 || q.queries[0] != want {
		t.Errorf("queries = %q, want [%q]", q.queries, want)
	}
}

// TestCheckPresenceDefaultCatalogBound runs the real catalog and checks that
// the query count is distinct source metrics x cluster batches, not mappings.
func TestCheckPresenceDefaultCatalogBound(t *testing.T) {
	c := defaultCatalog(t)
	var clusters []scope.Cluster
	for i := range presenceBatchSize + 1 {
		clusters = append(clusters, scope.Cluster{Name: fmt.Sprintf("spoke-%d", i)})
	}
	q := &presenceQuerier{series: map[string][]string{}}
	eng := &Engine{Catalog: c, Querier: q, Render: render.Options{SourceBindings: render.LegacyCollectorBindings()}, Concurrency: 8}
	report, err := eng.CheckPresence(context.Background(), clusters, time.Unix(0, 0), 0)
	if err != nil {
		t.Fatal(err)
	}

	sources := map[string]bool{}
	reasons := map[Code]int{}
	for i, m := range report.Measures {
		if m.Status == PresenceNotRunnable {
			reasons[m.Reason]++
			continue
		}
		for _, s := range c.Mappings[i].SourceMetrics {
			sources[s] = true
		}
	}
	if want := map[Code]int{CodeUnresolvedBinding: 41, CodeUnsupported: 2, CodeDisabled: 8}; fmt.Sprint(reasons) != fmt.Sprint(want) {
		t.Errorf("not-runnable reasons = %v, want %v", reasons, want)
	}
	if n := report.Counts()[PresenceAbsent]; n != 257 {
		t.Errorf("absent = %d, want 257", n)
	}
	if want := len(sources) * 2; len(q.queries) != want {
		t.Errorf("queries = %d, want %d (%d sources x 2 batches)", len(q.queries), want, len(sources))
	}
}

func TestCheckPresenceErrors(t *testing.T) {
	c := presenceCatalog()
	q := &presenceQuerier{}
	cases := []struct {
		name     string
		eng      *Engine
		clusters []scope.Cluster
		want     error
	}{
		{"no catalog", &Engine{Querier: q}, []scope.Cluster{{Name: "a"}}, ErrIncompleteEngine},
		{"no querier", &Engine{Catalog: c}, []scope.Cluster{{Name: "a"}}, ErrIncompleteEngine},
		{"no clusters", &Engine{Catalog: c, Querier: q}, nil, scope.ErrEmptyScope},
		{"blank cluster", &Engine{Catalog: c, Querier: q}, []scope.Cluster{{Name: "a"}, {}}, scope.ErrEmptyScope},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.eng.CheckPresence(context.Background(), tc.clusters, time.Unix(0, 0), 0); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCheckPresenceCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	eng := &Engine{Catalog: presenceCatalog(), Querier: &presenceQuerier{}, Render: render.Options{SourceBindings: render.LegacyCollectorBindings()}}
	if _, err := eng.CheckPresence(ctx, []scope.Cluster{{Name: "a"}}, time.Unix(0, 0), 0); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// zeroQuerier returns samples that must not count as presence: a zero count
// and a series without a cluster label.
type zeroQuerier struct{}

func (zeroQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return thanos.Result{Samples: []thanos.Sample{
		{Labels: map[string]string{"cluster": "spoke-1"}, Value: 0},
		{Labels: map[string]string{}, Value: 3},
	}}, nil
}

func TestCheckPresenceIgnoresZeroAndUnlabelled(t *testing.T) {
	eng := &Engine{Catalog: presenceCatalog(), Querier: zeroQuerier{}}
	report, err := eng.CheckPresence(context.Background(), []scope.Cluster{{Name: "spoke-1"}}, time.Unix(0, 0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if m := byDefinition(report)["only-a"]; m.Status != PresenceAbsent || m.Clusters["spoke-1"] {
		t.Errorf("only-a = %+v, want ABSENT on spoke-1", m)
	}
}
