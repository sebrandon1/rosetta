//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/validate"
)

// Values served by integration/manifests/seeded-exporter.yaml. Keep in sync
// with that file.
const (
	seededCapacityCores = 16
	seededMemoryBytes   = 17179869184 // 16 GiB
)

// TestSeededEvaluateExactRecords drives the full pipeline against synthetic
// series that carry the exact catalog metric names and a "cluster" label, and
// asserts exact records plus a deliberate DATA_UNAVAILABLE rejection.
func TestSeededEvaluateExactRecords(t *testing.T) {
	c := loadConfig()
	skipUnlessLive(t, c)
	if c.Mode != "kind" {
		t.Skip("seeded end-to-end runs on kind")
	}
	if !c.Seed {
		t.Skip("seeded end-to-end disabled (set ROSETTA_INTEGRATION_SEED=1)")
	}

	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	capM, ok := cat.ByName(catalog.ClassNodeCluster, "clusterCpuCapacityCores")
	if !ok {
		t.Fatal("clusterCpuCapacityCores missing from catalog")
	}
	memM, ok := cat.ByName(catalog.ClassKubernetesNode, "memoryTotalBytes")
	if !ok {
		t.Fatal("memoryTotalBytes missing from catalog")
	}
	omittedM, ok := cat.ByName(catalog.ClassNodeCluster, "clusterMemoryUsageBytes")
	if !ok {
		t.Fatal("clusterMemoryUsageBytes missing from catalog")
	}

	renderOpts := render.Options{SourceBindings: render.LegacyCollectorBindings()}
	sc := scope.Cluster{Name: c.Cluster, Nodes: []string{c.Node}}

	// Contamination pre-check: if the omission metric ever starts returning
	// seeded-cluster samples, the DATA_UNAVAILABLE assertion below is invalid.
	omitQ, err := render.Render(omittedM, sc, renderOpts)
	if err != nil {
		t.Fatal(err)
	}
	client := c.client()
	if r, qerr := client.Query(context.Background(), omitQ, time.Now()); qerr != nil {
		t.Fatalf("omission pre-check failed: %v", qerr)
	} else if len(r.Samples) != 0 {
		t.Fatalf("omission metric %q returned %d samples; the seed invalidates the assertion", omitQ, len(r.Samples))
	}

	resolver := project.StaticResolver{
		project.Key(catalog.ClassNodeCluster, c.Cluster):            {ID: "cluster-" + c.Cluster, TypeID: "type-node-cluster"},
		project.Key(catalog.ClassKubernetesNode, c.Cluster, c.Node): {ID: "node-" + c.Node, TypeID: "type-k8s-node"},
	}
	eng := &rosetta.Engine{
		Catalog:  cat,
		Querier:  client,
		Resolver: resolver,
		Render:   renderOpts,
	}

	start := time.Now().Add(-time.Minute)
	res, err := eng.Evaluate(context.Background(), rosetta.Request{
		JobID:         "integration",
		DefinitionIDs: []string{capM.DefinitionID, memM.DefinitionID, omittedM.DefinitionID},
		Clusters:      []scope.Cluster{sc},
		At:            time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	records := map[string]project.Record{}
	for _, r := range res.Records {
		records[r.PerformanceMeasurementDefinitionID] = r
	}
	if len(res.Records) != 2 {
		t.Fatalf("records = %d, want 2: %+v", len(res.Records), res.Records)
	}

	assertRecord(t, records, capM.DefinitionID, "cluster-"+c.Cluster, "type-node-cluster", seededCapacityCores, start)
	assertRecord(t, records, memM.DefinitionID, "node-"+c.Node, "type-k8s-node", seededMemoryBytes, start)

	if _, ok := records[omittedM.DefinitionID]; ok {
		t.Fatalf("omitted measure produced a record: %+v", records[omittedM.DefinitionID])
	}
	var omittedRejections int
	for _, rej := range res.Rejections {
		if rej.DefinitionID == omittedM.DefinitionID {
			omittedRejections++
			if rej.Code != rosetta.CodeDataUnavailable {
				t.Errorf("omitted measure rejection code = %s, want %s", rej.Code, rosetta.CodeDataUnavailable)
			}
		}
	}
	if omittedRejections != 1 {
		t.Errorf("omitted measure rejections = %d, want 1 (all: %+v)", omittedRejections, res.Rejections)
	}
	// The only acceptable diagnostic is deduplication of an identical replica.
	for _, d := range res.Diagnostics {
		if d.Code != validate.DiagDeduplicated {
			t.Errorf("unexpected diagnostic %s: %s", d.Code, d.Detail)
		}
	}
}

func assertRecord(t *testing.T, records map[string]project.Record, defID, wantResourceID, wantTypeID string, wantValue float64, after time.Time) {
	t.Helper()
	rec, ok := records[defID]
	if !ok {
		t.Fatalf("no record for definition %s", defID)
	}
	if rec.ResourceID != wantResourceID {
		t.Errorf("%s: ResourceID = %q, want %q", defID, rec.ResourceID, wantResourceID)
	}
	if rec.ResourceTypeID != wantTypeID {
		t.Errorf("%s: ResourceTypeID = %q, want %q", defID, rec.ResourceTypeID, wantTypeID)
	}
	if rec.MeasurementValue != wantValue {
		t.Errorf("%s: MeasurementValue = %v, want %v", defID, rec.MeasurementValue, wantValue)
	}
	if rec.IsSuspect {
		t.Errorf("%s: IsSuspect = true", defID)
	}
	if rec.MeasurementDimensions != nil {
		t.Errorf("%s: MeasurementDimensions = %+v, want nil", defID, rec.MeasurementDimensions)
	}
	if rec.PerformanceMeasurementJobID != "integration" {
		t.Errorf("%s: JobID = %q, want integration", defID, rec.PerformanceMeasurementJobID)
	}
	// Instant queries return the scrape timestamp, not the evaluation time.
	if rec.TimeStamp.Before(after) || rec.TimeStamp.After(time.Now().Add(30*time.Second)) {
		t.Errorf("%s: TimeStamp %v outside [%v, now+30s]", defID, rec.TimeStamp, after)
	}
}
