package project

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/validate"
)

func TestProject(t *testing.T) {
	m := &catalog.Mapping{DefinitionID: "def-1", Class: catalog.ClassKubernetesNode}
	ts := time.Unix(10, 0).UTC()
	res := StaticResolver{Key(catalog.ClassKubernetesNode, "spoke-1", "n1"): {ID: "node-1", TypeID: "type-node"}}
	series := []validate.Series{
		{Identity: map[string]string{"cluster": "spoke-1", "instance": "n1"}, Dimensions: map[string]string{"device": "sda"}, Value: 0.5, Timestamp: ts, Suspect: true},
		{Identity: map[string]string{"cluster": "spoke-1", "instance": "ghost"}, Dimensions: map[string]string{}, Value: 1, Timestamp: ts},
	}
	recs, unresolved, err := Project(context.Background(), res, "job-1", m, series)
	if err != nil {
		t.Fatal(err)
	}
	want := Record{PerformanceMeasurementJobID: "job-1", ResourceID: "node-1", ResourceTypeID: "type-node",
		PerformanceMeasurementDefinitionID: "def-1", TimeStamp: ts, MeasurementValue: 0.5, IsSuspect: true}
	if len(recs) != 1 || recs[0].ResourceID != want.ResourceID || recs[0].MeasurementDimensions["device"] != "sda" ||
		!recs[0].IsSuspect || recs[0].PerformanceMeasurementDefinitionID != "def-1" || recs[0].PerformanceMeasurementJobID != "job-1" {
		t.Fatalf("records = %+v", recs)
	}
	if len(unresolved) != 1 || unresolved[0].Identity["instance"] != "ghost" {
		t.Errorf("unresolved = %+v", unresolved)
	}
}

type failingResolver struct{}

func (failingResolver) Resolve(context.Context, string, map[string]string) (Resource, bool, error) {
	return Resource{}, false, errors.New("inventory down")
}

func TestProjectResolverError(t *testing.T) {
	m := &catalog.Mapping{Class: catalog.ClassNodeCluster}
	_, _, err := Project(context.Background(), failingResolver{}, "", m, []validate.Series{{Identity: map[string]string{"cluster": "c"}}})
	if err == nil {
		t.Fatal("expected error")
	}
}

// A converted series carries its unit in the record's dimensions, and the
// input dimensions map is left alone.
func TestProjectAddsReportedUnit(t *testing.T) {
	m := &catalog.Mapping{DefinitionID: "def-1", Class: catalog.ClassKubernetesNode}
	res := StaticResolver{Key(catalog.ClassKubernetesNode, "spoke-1", "n1"): {ID: "node-1"}}
	dims := map[string]string{"device": "sda"}
	series := []validate.Series{{
		Identity:     map[string]string{"cluster": "spoke-1", "instance": "n1"},
		Dimensions:   dims,
		Value:        0.42,
		Timestamp:    time.Unix(10, 0).UTC(),
		ReportedUnit: "ratio",
	}}
	recs, _, err := Project(context.Background(), res, "job-1", m, series)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	if got := recs[0].MeasurementDimensions["unit"]; got != "ratio" {
		t.Errorf("unit = %q, want ratio", got)
	}
	if got := recs[0].MeasurementDimensions["device"]; got != "sda" {
		t.Errorf("device = %q, want sda", got)
	}
	if _, mutated := dims["unit"]; mutated {
		t.Error("input dimensions map was mutated")
	}
}

// recordingResolver remembers the identities it was asked to resolve.
type recordingResolver struct{ ids []map[string]string }

func (r *recordingResolver) Resolve(_ context.Context, _ string, id map[string]string) (Resource, bool, error) {
	r.ids = append(r.ids, id)
	return Resource{}, false, nil
}

// The series clusterID reaches the resolver and the unresolved report, and
// the series identity itself is left alone.
func TestProjectPassesClusterID(t *testing.T) {
	m := &catalog.Mapping{Class: catalog.ClassNodeCluster}
	ident := map[string]string{"cluster": "c"}
	r := &recordingResolver{}
	_, unresolved, err := Project(context.Background(), r, "", m, []validate.Series{
		{Identity: ident, ClusterID: "uuid-1"},
		{Identity: map[string]string{"cluster": "d"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.ids[0][validate.ClusterIDLabel] != "uuid-1" || unresolved[0].Identity[validate.ClusterIDLabel] != "uuid-1" {
		t.Errorf("resolver saw %v, unresolved %v; want clusterID uuid-1", r.ids[0], unresolved[0].Identity)
	}
	if _, ok := r.ids[1][validate.ClusterIDLabel]; ok {
		t.Errorf("series without clusterID got one: %v", r.ids[1])
	}
	if _, ok := ident[validate.ClusterIDLabel]; ok {
		t.Error("series identity was modified")
	}
}
