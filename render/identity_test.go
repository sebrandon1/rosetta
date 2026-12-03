package render

import (
	"slices"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/scope"
)

func TestCheckIdentityAggregation(t *testing.T) {
	identity := []string{"cluster", "node"}
	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"by drops node", "sum by (cluster) (metric)", []string{"node"}},
		{"by keeps all", "sum by (cluster, node) (metric)", nil},
		{"by reordered", "avg by (node, cluster) (metric)", nil},
		{"by quoted label", `sum by ("cluster", "node") (metric)`, nil},
		{"without keeps all", "sum without (pod) (metric)", nil},
		{"without drops node", "sum without (pod, node) (metric)", []string{"node"}},
		{"no grouping drops all", "sum(metric)", []string{"cluster", "node"}},
		{"nested argument", "sum by (cluster) (rate(metric[5m]))", []string{"node"}},
		{"count_values drops all", `count_values("version", metric)`, []string{"cluster", "node"}},
		{"paren in label value", `sum by (cluster, node) (metric{reason="("})`, nil},
		{"no aggregation", "metric", nil},
		{"binary operator", "sum(metric) / sum(other)", nil},
		{"function call", "abs(metric)", nil},
		{"unbalanced", "sum by (cluster) (metric", nil},
		{"not an aggregation", "max_over_time(metric[5m])", nil},
		{"escaped quote", `sum by (cluster, node) (metric{reason="a\"b"})`, nil},
		{"trailing comma", "sum by (cluster,) (metric)", []string{"node"}},
		{"unbalanced grouping", "sum by (cluster (metric)", nil},
		{"naked aggregator", "sum", nil},
		{"keyword without space", "sum by(metric)", nil},
		{"postfix by drops node", "count(metric) by (cluster)", []string{"node"}},
		{"postfix by keeps all", "count(metric) by (cluster, node)", nil},
		{"postfix without drops node", "sum(metric) without (node)", []string{"node"}},
		{"postfix no grouping", "count(metric)", []string{"cluster", "node"}},
		{"postfix with trailing expression", "count(metric) by (cluster) / 2", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckIdentityAggregation(tc.query, identity)
			if !slices.Equal(got, tc.want) {
				t.Errorf("dropped = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAggregateByIdentity(t *testing.T) {
	identity := []string{"node", "cluster"}
	got := AggregateByIdentity("sum by (cluster) (metric)", identity)
	want := "sum by (cluster,node) (sum by (cluster) (metric))"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	for _, unchanged := range []string{
		"sum by (cluster, node) (metric)",
		"metric",
	} {
		if got := AggregateByIdentity(unchanged, identity); got != unchanged {
			t.Errorf("AggregateByIdentity(%q) = %q, want unchanged", unchanged, got)
		}
	}
	if got := AggregateByIdentity("sum(metric)", nil); got != "sum(metric)" {
		t.Errorf("no identity labels changed the query: %q", got)
	}
}

func TestRenderAggregateByIdentityOption(t *testing.T) {
	m := &catalog.Mapping{
		DefinitionID:   "id",
		Name:           "identityMeasure",
		Class:          catalog.ClassKubernetesNode,
		SourceChannel:  ChannelPlatformAllowlist,
		PromQL:         `sum by (cluster) (metric{${scope}})`,
		IdentityLabels: []string{"cluster", "node"},
	}
	cluster := scope.Cluster{Name: "spoke-1"}
	opts := Options{SourceBindings: LegacyCollectorBindings(), AggregateByIdentity: true}
	got, err := Render(m, cluster, opts)
	if err != nil {
		t.Fatal(err)
	}
	want := `sum by (cluster,node) (sum by (cluster) (metric{cluster="spoke-1"}))`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	m.SumBy = []string{"cluster"}
	got, err = Render(m, cluster, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got != `sum by (cluster) (sum by (cluster) (metric{cluster="spoke-1"}))` {
		t.Errorf("SumBy override should win, got %q", got)
	}
}
