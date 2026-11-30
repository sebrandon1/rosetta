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
