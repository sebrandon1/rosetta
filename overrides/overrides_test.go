package overrides

import (
	"strings"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
)

func loaded(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDefaultAppliesCleanly(t *testing.T) {
	c := loaded(t)
	ov, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(c, ov); err != nil {
		t.Fatal(err)
	}
	m, _ := c.ByName(catalog.ClassNodeCluster, "clusterCpuCapacityCores")
	if strings.Join(m.SumBy, ",") != "cluster" {
		t.Errorf("SumBy = %v, want [cluster]", m.SumBy)
	}
	m, _ = c.ByName(catalog.ClassKubernetesNode, "legacyCapacityPods")
	if m.Disabled == "" {
		t.Error("legacyCapacityPods should be disabled")
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]string{
		"both actions": `{"overrides":[{"class":"c","name":"n","sumBy":["cluster"],"disable":"x","reason":"r","evidence":"e"}]}`,
		"no action":    `{"overrides":[{"class":"c","name":"n","evidence":"e"}]}`,
		"no evidence":  `{"overrides":[{"class":"c","name":"n","disable":"x"}]}`,
		"sumBy no why": `{"overrides":[{"class":"c","name":"n","sumBy":["cluster"],"evidence":"e"}]}`,
		"missing name": `{"overrides":[{"class":"c","disable":"x","evidence":"e"}]}`,
		"invalid json": `{`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(doc)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestApplyRejectsUnknownMapping(t *testing.T) {
	err := Apply(loaded(t), []Override{{Class: "NodeCluster", Name: "nope", Disable: "x", Evidence: "e"}})
	if err == nil {
		t.Fatal("expected error")
	}
}

// Apply validates its input even when the caller built the list in code
// instead of going through Parse.
func TestApplyRejectsInvalidOverride(t *testing.T) {
	err := Apply(loaded(t), []Override{{Class: "NodeCluster", Name: "clusterCpuUtilization", Disable: "x"}})
	if err == nil {
		t.Fatal("expected an error for an override with no evidence")
	}
}

func TestApplyRejectsNonIdentitySumBy(t *testing.T) {
	err := Apply(loaded(t), []Override{{Class: "NodeCluster", Name: "clusterCpuCapacityCores", SumBy: []string{"node"}, Reason: "r", Evidence: "e"}})
	if err == nil {
		t.Fatal("expected error")
	}
}
