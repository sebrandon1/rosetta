package catalog

import (
	"slices"
	"strings"
	"testing"
)

func TestTier0Resolves(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(Tier0Names); got != 20 {
		t.Fatalf("Tier0Names = %d, want 20", got)
	}
	got, err := c.Tier0()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(Tier0Names) {
		t.Fatalf("Tier0() = %d mappings, want %d", len(got), len(Tier0Names))
	}
	for i, m := range got {
		if m == nil {
			t.Fatalf("Tier0()[%d] is nil", i)
		}
		if m.Name != Tier0Names[i] {
			t.Errorf("Tier0()[%d].Name = %q, want %q", i, m.Name, Tier0Names[i])
		}
		if !slices.Contains(Tier0Classes, m.Class) {
			t.Errorf("%s is in class %s, outside Tier0Classes", m.Name, m.Class)
		}
	}
}

func TestTier0ClassOrder(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.tier0Lookup("cpuUtilization")
	if !ok {
		t.Fatal("cpuUtilization not found")
	}
	// cpuUtilization also exists as a PhysicalServer measure; the lookup must
	// stop at the first class in Tier0Classes.
	if m.Class != ClassKubernetesNode {
		t.Fatalf("cpuUtilization class = %v, want %s", m.Class, ClassKubernetesNode)
	}
	if _, ok := c.ByName(ClassPhysicalServer, "cpuUtilization"); !ok {
		t.Error("test premise broken: expected a PhysicalServer variant")
	}
}

func TestTier0MissingMeasure(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// Drop one mapping from the index, leaving the catalog otherwise intact.
	missing := Tier0Names[0]
	delete(c.byName, [2]string{ClassKubernetesNode, missing})
	delete(c.byName, [2]string{ClassNodeCluster, missing})

	_, err = c.Tier0()
	if err == nil {
		t.Fatal("expected an error for the missing measure")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("err = %v, want it to name %q", err, missing)
	}
}
