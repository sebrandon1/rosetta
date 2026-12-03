package validate

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/thanos"
)

var t0 = time.Unix(1_000, 0).UTC()

func sample(v float64, kv ...string) thanos.Sample {
	l := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return thanos.Sample{Labels: l, Value: v, Timestamp: t0}
}

func codes(d []Diagnostic) map[string]int {
	m := map[string]int{}
	for _, x := range d {
		m[x.Code]++
	}
	return m
}

var nodeMapping = &catalog.Mapping{IdentityLabels: []string{"cluster", "instance"}}

func TestNormalizeNodeMapping(t *testing.T) {
	got, diags, err := Normalize(nodeMapping, "ratio", []thanos.Sample{
		sample(0.15, "cluster", "c", "instance", "n1", "pod", "node-exporter-a", "clusterID", "x"),
		sample(0.25, "cluster", "c", "instance", "n2"),
		sample(0.25, "cluster", "c"),                         // missing instance
		sample(math.NaN(), "cluster", "c", "instance", "n3"), // non-finite
		sample(1.5, "cluster", "c", "instance", "n4"),        // out of range
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("series = %d, want 3: %+v", len(got), got)
	}
	if len(got[0].Dimensions) != 0 {
		t.Errorf("explicit-dims mapping kept undeclared labels: %v", got[0].Dimensions)
	}
	if !got[2].Suspect || got[0].Suspect {
		t.Errorf("suspect flags wrong: %+v", got)
	}
	c := codes(diags)
	if c[DiagMissingID] != 1 || c[DiagNonFinite] != 1 || c[DiagOutOfRange] != 1 {
		t.Errorf("diags = %v", c)
	}
}

func TestNormalizeDeduplicatesEquivalentForwardedSeries(t *testing.T) {
	// The same series forwarded twice, once with a prometheus label: equal values collapse.
	newer := sample(3, "cluster", "c", "instance", "n1")
	newer.Timestamp = t0.Add(time.Minute)
	got, diags, err := Normalize(nodeMapping, "count", []thanos.Sample{
		sample(3, "cluster", "c", "instance", "n1", "prometheus", "openshift-monitoring/k8s"),
		newer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || codes(diags)[DiagDeduplicated] != 1 {
		t.Fatalf("got %+v diags %v", got, diags)
	}
	if !got[0].Timestamp.Equal(newer.Timestamp) {
		t.Errorf("kept timestamp %v, want newest %v", got[0].Timestamp, newer.Timestamp)
	}
}

func TestNormalizeRejectsCapacitySplitByRole(t *testing.T) {
	m := &catalog.Mapping{IdentityLabels: []string{"cluster"}}
	_, _, err := Normalize(m, "cores", []thanos.Sample{
		sample(24, "cluster", "c", "label_node_role_kubernetes_io", "master"),
		sample(108, "cluster", "c"),
	})
	if !errors.Is(err, ErrAmbiguousSeries) {
		t.Fatalf("err = %v, want ErrAmbiguousSeries", err)
	}
}

func TestNormalizePreserveAllKeepsDimensions(t *testing.T) {
	m := &catalog.Mapping{
		IdentityLabels:  []string{"cluster"},
		FixedMatchers:   map[string]string{"resource": "cpu"},
		DimensionPolicy: &catalog.DimensionPolicy{Mode: catalog.DimensionModePreserveAll, ExcludeLabels: []string{"__name__", "cluster"}},
	}
	got, _, err := Normalize(m, "bytes", []thanos.Sample{
		sample(1, "cluster", "c", "namespace", "a", "pod", "p1", "resource", "cpu", "tenant_id", "t", "prometheus", "x"),
		sample(2, "cluster", "c", "namespace", "a", "pod", "p2", "resource", "cpu", "tenant_id", "t"),
	})
	if err != nil {
		t.Fatalf("per-pod series must be distinct dimensions, got %v", err)
	}
	want := map[string]string{"namespace": "a", "pod": "p1"}
	if len(got) != 2 || len(got[0].Dimensions) != 2 || got[0].Dimensions["pod"] != want["pod"] {
		t.Fatalf("dimensions = %+v", got)
	}
}

func TestNormalizePercentLooksLikeRatio(t *testing.T) {
	_, diags, err := Normalize(nodeMapping, "percent", []thanos.Sample{sample(0.2, "cluster", "c", "instance", "n1")})
	if err != nil {
		t.Fatal(err)
	}
	if codes(diags)[DiagPercentAsRatio] != 1 {
		t.Errorf("diags = %v", diags)
	}
}

func TestNormalizeUnknownUnitSkipsRange(t *testing.T) {
	got, diags, err := Normalize(nodeMapping, "", []thanos.Sample{sample(-5, "cluster", "c", "instance", "n1")})
	if err != nil || len(diags) != 0 || got[0].Suspect {
		t.Fatalf("got %+v diags %v err %v", got, diags, err)
	}
}

func TestNormalizeDeclaredDimensionMissingOnSeries(t *testing.T) {
	m := &catalog.Mapping{IdentityLabels: []string{"cluster", "instance"}, DimensionLabels: []string{"device", "mountpoint"}}
	got, _, err := Normalize(m, "bytes", []thanos.Sample{sample(1, "cluster", "c", "instance", "n1", "device", "sda")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[0].Dimensions["mountpoint"]; ok || got[0].Dimensions["device"] != "sda" {
		t.Errorf("dimensions = %v", got[0].Dimensions)
	}
}

// clusterID is carried beside the identity, and a forwarded copy without it
// does not hide the copy that has it.
func TestNormalizeKeepsClusterID(t *testing.T) {
	newer := sample(3, "cluster", "c", "instance", "n1")
	newer.Timestamp = t0.Add(time.Minute)
	got, _, err := Normalize(nodeMapping, "count", []thanos.Sample{
		sample(3, "cluster", "c", "instance", "n1", "clusterID", "uuid-1"),
		newer,
		sample(4, "cluster", "c", "instance", "n2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ClusterID != "uuid-1" || got[1].ClusterID != "" {
		t.Fatalf("got %+v, want clusterID uuid-1 on n1 only", got)
	}
	if _, ok := got[0].Identity[ClusterIDLabel]; ok {
		t.Errorf("clusterID leaked into the identity: %v", got[0].Identity)
	}
}

func TestSkewTolerance(t *testing.T) {
	if got := (Options{}).SkewTolerance(); got != DefaultSampleSkewTolerance {
		t.Errorf("default = %v, want %v", got, DefaultSampleSkewTolerance)
	}
	if got := (Options{SampleSkewTolerance: time.Minute}).SkewTolerance(); got != time.Minute {
		t.Errorf("configured = %v, want 1m", got)
	}
}

func TestPhysicalServerIdentity(t *testing.T) {
	m := &catalog.Mapping{Class: catalog.ClassPhysicalServer, IdentityLabels: []string{"cluster"}}
	at := time.Unix(1700000000, 0)
	samples := []thanos.Sample{{
		Labels: map[string]string{"cluster": "c", "node_name": "ns~bmh", "device": "sda"},
		Value:  1, Timestamp: at,
	}}
	series, diags, err := NormalizeWith(m, "", samples, Options{})
	if err != nil || len(diags) != 0 || len(series) != 1 {
		t.Fatalf("series = %+v, diags = %+v, err = %v", series, diags, err)
	}
	if series[0].Identity["node_name"] != "ns~bmh" {
		t.Errorf("identity = %v, want node_name", series[0].Identity)
	}
	if _, ok := series[0].Dimensions["node_name"]; ok {
		t.Errorf("node_name leaked into dimensions: %v", series[0].Dimensions)
	}

	missing := []thanos.Sample{{Labels: map[string]string{"cluster": "c"}, Value: 1, Timestamp: at}}
	if _, diags, _ := NormalizeWith(m, "", missing, Options{}); len(diags) == 0 {
		t.Error("expected MISSING_IDENTITY_LABEL for a hardware series without node_name")
	}
}
