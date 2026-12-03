package dictionary

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestBuildEmbedded(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	d := Build(c)

	if got, want := d.Len(), len(c.Definitions); got != want {
		t.Fatalf("entries = %d, want %d (one per definition)", got, want)
	}
	if len(d.Unmapped) != 0 {
		t.Fatalf("unmapped = %d, want 0 for the embedded catalog", len(d.Unmapped))
	}
	if len(d.Classes) != 3 {
		t.Fatalf("classes = %d, want 3", len(d.Classes))
	}

	wantCounts := map[string]int{
		catalog.ClassKubernetesNode: 52,
		catalog.ClassNodeCluster:    236,
		catalog.ClassPhysicalServer: 20,
	}
	seen := map[string]bool{}
	prevClass := ""
	for _, class := range d.Classes {
		if class.Class <= prevClass {
			t.Fatalf("classes not sorted: %q after %q", class.Class, prevClass)
		}
		prevClass = class.Class
		if got, want := len(class.Entries), wantCounts[class.Class]; got != want {
			t.Errorf("%s entries = %d, want %d", class.Class, got, want)
		}
		prevID := ""
		for _, e := range class.Entries {
			if e.Class != class.Class {
				t.Errorf("entry %s in class %s has class %s", e.DefinitionID, class.Class, e.Class)
			}
			if e.DefinitionID <= prevID {
				t.Errorf("entries not sorted by definition ID: %s after %s", e.DefinitionID, prevID)
			}
			prevID = e.DefinitionID
			if seen[e.DefinitionID] {
				t.Errorf("definition %s appears more than once", e.DefinitionID)
			}
			seen[e.DefinitionID] = true
		}
	}
	if len(seen) != len(c.Definitions) {
		t.Errorf("distinct definitions = %d, want %d", len(seen), len(c.Definitions))
	}

	m, ok := c.ByName(catalog.ClassKubernetesNode, "allocatableCpuCores")
	if !ok {
		t.Fatal("embedded catalog is missing allocatableCpuCores")
	}
	e := find(t, d, m.DefinitionID)
	if e.Unit != "cores" || e.MeasurementType != "GAUGE" {
		t.Errorf("entry = %+v, want unit cores and type GAUGE", e)
	}
	if e.MeasureSet != "" || e.DimensionPolicy != "" {
		t.Errorf("entry = %+v, want no declared role or dimension policy", e)
	}

	p, ok := c.ByName(catalog.ClassKubernetesNode, "instance:node_filesystem_usage:sum")
	if !ok {
		t.Fatal("embedded catalog is missing instance:node_filesystem_usage:sum")
	}
	e = find(t, d, p.DefinitionID)
	if e.MeasureSet != "SOURCE_MEASUREMENT" || e.DimensionPolicy != catalog.DimensionModePreserveAll {
		t.Errorf("entry = %+v, want role SOURCE_MEASUREMENT and preserve-all policy", e)
	}
}

func TestBuildUnmapped(t *testing.T) {
	unit := "count"
	c := &catalog.Catalog{
		Definitions: map[string]catalog.Definition{
			"mapped": {
				ID: "mapped", Name: "mappedMeasure", Class: catalog.ClassNodeCluster,
				Description: "a mapped measure", CollectionMethod: &unit, Unit: &unit,
			},
			"orphan": {
				ID: "orphan", Name: "orphanMeasure", Class: catalog.ClassPhysicalServer,
				Description: "no mapping", Unit: &unit,
			},
			"orphan-node": {
				ID: "orphan-node", Name: "orphanNodeMeasure", Class: catalog.ClassNodeCluster,
				Description: "no mapping either", Unit: &unit,
			},
		},
		Mappings: []*catalog.Mapping{{
			DefinitionID: "mapped", Name: "mappedMeasure", Class: catalog.ClassNodeCluster,
			DimensionLabels: []string{"namespace"}, MeasurementRole: "SOURCE_MEASUREMENT",
			DimensionPolicy: &catalog.DimensionPolicy{Mode: catalog.DimensionModePreserveAll},
		}},
	}

	d := Build(c)
	if got := d.Len(); got != 1 {
		t.Fatalf("mapped entries = %d, want 1", got)
	}
	if len(d.Unmapped) != 2 {
		t.Fatalf("unmapped = %d, want 2", len(d.Unmapped))
	}
	if d.Unmapped[0].DefinitionID != "orphan-node" || d.Unmapped[1].DefinitionID != "orphan" {
		t.Errorf("unmapped order = %s, %s; want class then definition ID",
			d.Unmapped[0].DefinitionID, d.Unmapped[1].DefinitionID)
	}
	if d.Unmapped[1].Name != "orphanMeasure" || d.Unmapped[1].MappingName != "" {
		t.Errorf("unmapped entry = %+v", d.Unmapped[1])
	}
	e := find(t, d, "mapped")
	if e.MappingName != "mappedMeasure" || len(e.Dimensions) != 1 || e.Dimensions[0] != "namespace" {
		t.Errorf("mapped entry = %+v", e)
	}
}

func TestGoldenEmbedded(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	d := Build(c)

	var b strings.Builder
	for _, class := range d.Classes {
		for _, e := range class.Entries {
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				e.Class, e.DefinitionID, e.Name, e.MeasurementType, e.Unit,
				e.MeasureSet, e.MappingName, strings.Join(e.Dimensions, ","))
		}
	}
	for _, e := range d.Unmapped {
		fmt.Fprintf(&b, "UNMAPPED\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			e.Class, e.DefinitionID, e.Name, e.MeasurementType, e.Unit,
			e.MeasureSet, strings.Join(e.Dimensions, ","))
	}

	path := filepath.Join("testdata", "dictionary.golden.txt")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./dictionary -update)", err)
	}
	if b.String() != string(want) {
		t.Fatalf("dictionary golden mismatch; run go test ./dictionary -update")
	}
}

func find(t *testing.T, d *Dictionary, id string) Entry {
	t.Helper()
	for _, class := range d.Classes {
		for _, e := range class.Entries {
			if e.DefinitionID == id {
				return e
			}
		}
	}
	t.Fatalf("definition %s not found", id)
	return Entry{}
}
