package spoof

import (
	"context"
	"strconv"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
)

func TestFixtureRequiresNodes(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Fixture(c, scope.Cluster{Name: "c"}, nil, render.Options{}); err == nil {
		t.Fatal("expected error with no nodes")
	}
}

func TestFixtureSkipsUnrenderableMappings(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	// Without source bindings, mappings that need one don't render, so they
	// get no fixture. Some mappings (PhysicalServer measures reusing node
	// metrics) render the same query and share one fixture, as they would
	// share one Thanos answer.
	cl := scope.Cluster{Name: "c"}
	fx, err := Fixture(c, cl, []string{"n"}, render.Options{})
	if err != nil {
		t.Fatal(err)
	}
	renderable, queries := 0, map[string]bool{}
	for _, m := range c.Mappings {
		if q, err := render.Render(m, cl, render.Options{}); err == nil {
			renderable++
			queries[q] = true
			if _, ok := fx[q]; !ok {
				t.Errorf("%s: no fixture for %s", m.Name, q)
			}
		}
	}
	if len(fx) != len(queries) || renderable == len(c.Mappings) {
		t.Errorf("fixtures = %d, renderable = %d of %d", len(fx), renderable, len(c.Mappings))
	}
}

func TestValueFitsUnit(t *testing.T) {
	ranges := map[string][2]float64{
		"ratio":   {0, 1},
		"percent": {1, 100},
		"boolean": {0, 1},
		"celsius": {30, 70},
		"bytes":   {1 << 30, 1<<30 + 1<<36},
		"cores":   {1, 65},
		"count":   {0, 100},
		"status":  {0, 100},
		"":        {0, 100},
		"bytes/s": {0, 1000},
	}
	for unit, r := range ranges {
		for i := range 50 {
			v, err := strconv.ParseFloat(value("m", unit, i), 64)
			if err != nil {
				t.Fatal(err)
			}
			if v < r[0] || v > r[1] {
				t.Errorf("unit %q: value %v outside [%v, %v]", unit, v, r[0], r[1])
			}
		}
	}
}

func TestDimensionSets(t *testing.T) {
	preserveAll := &catalog.Mapping{DimensionPolicy: &catalog.DimensionPolicy{Mode: catalog.DimensionModePreserveAll}}
	if got := dimensionSets(preserveAll, 0); len(got) != 2 || got[0]["pod"] == got[1]["pod"] {
		t.Errorf("preserve-all sets = %v, want two distinct", got)
	}
	declared := &catalog.Mapping{DimensionLabels: []string{"device"}}
	if got := dimensionSets(declared, 1); len(got) != 2 || got[0]["device"] != "device-1-0" {
		t.Errorf("declared sets = %v", got)
	}
	if got := dimensionSets(&catalog.Mapping{}, 0); len(got) != 1 || got[0] != nil {
		t.Errorf("no-dimension sets = %v", got)
	}
}

func TestResolver(t *testing.T) {
	r, ok, err := Resolver{}.Resolve(context.Background(), "KubernetesNode", map[string]string{"cluster": "c", "node": "n1"})
	if err != nil || !ok || r.ID != "kubernetesnode/c/n1" || r.TypeID != "type-kubernetesnode" {
		t.Fatalf("got %+v ok=%v err=%v", r, ok, err)
	}
}
