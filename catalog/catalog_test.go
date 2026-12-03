package catalog

import (
	"testing"
	"testing/fstest"
)

func TestLoadEmbedded(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(c.Mappings); got != 308 {
		t.Fatalf("mappings = %d, want 308", got)
	}
	if got := len(c.Definitions); got != 308 {
		t.Fatalf("definitions = %d, want 308", got)
	}
	m, ok := c.ByName(ClassKubernetesNode, "cpuUtilization")
	if !ok {
		t.Fatal("cpuUtilization not found")
	}
	if got := c.Unit(m); got != "percent" {
		t.Errorf("cpuUtilization unit = %q, want percent", got)
	}
	if byID, _ := c.ByID(m.DefinitionID); byID != m {
		t.Error("ByID and ByName disagree")
	}
	d := c.Definitions[m.DefinitionID]
	if d.Name != "cpuUtilization" || d.Class != ClassKubernetesNode || d.Description == "" {
		t.Errorf("definition = %+v, want name, class and description from the source file", d)
	}
	if got := d.CollectionMethodOrEmpty(); got != "GAUGE" {
		t.Errorf("collection method = %q, want GAUGE", got)
	}
	if got := len(c.Dictionaries); got != 3 {
		t.Fatalf("dictionaries = %d, want 3", got)
	}
	for _, dict := range c.Dictionaries {
		if dict.Status != "DRAFT_REQUIRES_VALIDATION" || dict.StandardsValidation.Publishable {
			t.Errorf("dictionary %s: status=%q publishable=%v", dict.Class, dict.Status, dict.StandardsValidation.Publishable)
		}
	}
	if d.Status != "DRAFT_REQUIRES_VALIDATION" {
		t.Errorf("definition status = %q, want the file status", d.Status)
	}
}

func TestLoadFSRejectsMappingWithoutDefinition(t *testing.T) {
	fsys := fstest.MapFS{
		"prometheus-mappings.json": {Data: []byte(`{"mappings":[{"performanceMeasureDefinitionId":"x","measurementName":"a","measureObjectClass":"NodeCluster"}]}`)},
		"cluster-resource.json":    {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
		"node-cluster.json":        {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
		"physical-server.json":     {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
	}
	if _, err := LoadFS(fsys); err == nil {
		t.Fatal("expected error for mapping without definition")
	}
}

func TestLoadFSRejectsDuplicateMapping(t *testing.T) {
	defs := `{"performanceMeasureDefinitions":[{"performanceMeasureDefinitionId":"x","measurementName":"a","measureObjectClass":"NodeCluster"}]}`
	fsys := fstest.MapFS{
		"prometheus-mappings.json": {Data: []byte(`{"mappings":[{"performanceMeasureDefinitionId":"x"},{"performanceMeasureDefinitionId":"x"}]}`)},
		"cluster-resource.json":    {Data: []byte(defs)},
		"node-cluster.json":        {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
		"physical-server.json":     {Data: []byte(`{"performanceMeasureDefinitions":[]}`)},
	}
	if _, err := LoadFS(fsys); err == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestCollectionMethodOrEmpty(t *testing.T) {
	method := "GAUGE"
	if got := (Definition{CollectionMethod: &method}).CollectionMethodOrEmpty(); got != "GAUGE" {
		t.Errorf("got %q", got)
	}
	if got := (Definition{}).CollectionMethodOrEmpty(); got != "" {
		t.Errorf("nil collection method: got %q", got)
	}
}

func TestUnitOrEmpty(t *testing.T) {
	u := "bytes"
	if got := (Definition{Unit: &u}).UnitOrEmpty(); got != "bytes" {
		t.Errorf("got %q", got)
	}
	if got := (Definition{}).UnitOrEmpty(); got != "" {
		t.Errorf("nil unit: got %q", got)
	}
}

func TestLoadFSMissingAndInvalidFiles(t *testing.T) {
	if _, err := LoadFS(fstest.MapFS{}); err == nil {
		t.Error("expected error for missing files")
	}
	bad := fstest.MapFS{"prometheus-mappings.json": {Data: []byte(`{`)}}
	if _, err := LoadFS(bad); err == nil {
		t.Error("expected error for invalid JSON")
	}
	noDefs := fstest.MapFS{"prometheus-mappings.json": {Data: []byte(`{"mappings":[]}`)}}
	if _, err := LoadFS(noDefs); err == nil {
		t.Error("expected error for missing definition files")
	}
}
