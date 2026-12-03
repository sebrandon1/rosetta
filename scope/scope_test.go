package scope

import (
	"errors"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
)

func TestMatchers(t *testing.T) {
	nodeMapping := &catalog.Mapping{IdentityLabels: []string{"cluster", "instance"}}
	ksmMapping := &catalog.Mapping{IdentityLabels: []string{"cluster", "node"}}
	clusterMapping := &catalog.Mapping{IdentityLabels: []string{"cluster"}}

	cases := []struct {
		name  string
		scope Cluster
		m     *catalog.Mapping
		want  string
	}{
		{"cluster only", Cluster{Name: "spoke-1"}, nodeMapping, `cluster="spoke-1"`},
		{"one node", Cluster{Name: "spoke-1", Nodes: []string{"n1.example.com"}}, nodeMapping, `cluster="spoke-1",instance="n1.example.com"`},
		{"node label", Cluster{Name: "spoke-1", Nodes: []string{"n1"}}, ksmMapping, `cluster="spoke-1",node="n1"`},
		{"several nodes escaped and sorted", Cluster{Name: "spoke-1", Nodes: []string{"n2.example.com", "n1.example.com", "n2.example.com"}}, nodeMapping,
			`cluster="spoke-1",instance=~"n1\\.example\\.com|n2\\.example\\.com"`},
		{"nodes ignored for cluster mapping", Cluster{Name: "spoke-1", Nodes: []string{"n1"}}, clusterMapping, `cluster="spoke-1"`},
		{"quotes escaped", Cluster{Name: `a"b\c`}, clusterMapping, `cluster="a\"b\\c"`},
		{"several clusters", Cluster{Names: []string{"spoke-2", "spoke-1", "spoke-2"}}, nodeMapping, `cluster=~"spoke-1|spoke-2"`},
		{"name and names merged", Cluster{Name: "spoke-1", Names: []string{"spoke-2"}}, nodeMapping, `cluster=~"spoke-1|spoke-2"`},
		{"cluster and node matchers", Cluster{Names: []string{"spoke-1", "spoke-2"}, Nodes: []string{"n1"}}, ksmMapping,
			`cluster=~"spoke-1|spoke-2",node="n1"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.scope.Matchers(tc.m)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestClusters(t *testing.T) {
	if got := (Cluster{}).Clusters(); len(got) != 0 {
		t.Errorf("empty scope clusters = %v", got)
	}
	got := Cluster{Name: "b", Names: []string{"a", "b", ""}}.Clusters()
	want := []string{"a", "b"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("clusters = %v, want %v", got, want)
	}
	if name := (Cluster{Name: "b", Names: []string{"a"}}).ScopeName(); name != "a,b" {
		t.Errorf("scope name = %q, want a,b", name)
	}
}

func TestMatchersEmptyScope(t *testing.T) {
	m := &catalog.Mapping{IdentityLabels: []string{"cluster", "instance"}}
	for name, c := range map[string]Cluster{
		"no cluster":        {},
		"blank node in set": {Name: "c", Nodes: []string{"a", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := c.Matchers(m); !errors.Is(err, ErrEmptyScope) {
				t.Fatalf("err = %v, want ErrEmptyScope", err)
			}
		})
	}
}
