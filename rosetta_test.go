package rosetta

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
	"github.com/sebrandon1/rosetta/validate"
)

var update = flag.Bool("update", false, "rewrite golden files")

var nodes = []string{"master-0", "master-1", "master-2", "worker-0", "worker-1"}

// tier0 is the Tier-0 golden set from proposal section 9.6 that the catalog maps.
var tier0 = []struct{ class, name string }{
	{catalog.ClassKubernetesNode, "cpuUtilization"},
	{catalog.ClassKubernetesNode, "numCpu"},
	{catalog.ClassKubernetesNode, "load1PerCpu"},
	{catalog.ClassKubernetesNode, "memoryUtilization"},
	{catalog.ClassKubernetesNode, "memoryAvailableBytes"},
	{catalog.ClassKubernetesNode, "memoryTotalBytes"},
	{catalog.ClassKubernetesNode, "filesystemUtilization"},
	{catalog.ClassKubernetesNode, "filesystemAvailBytes"},
	{catalog.ClassKubernetesNode, "networkReceiveThroughput"},
	{catalog.ClassKubernetesNode, "networkTransmitThroughput"},
	{catalog.ClassKubernetesNode, "networkReceiveDrops"},
	{catalog.ClassKubernetesNode, "networkTransmitDrops"},
	{catalog.ClassKubernetesNode, "majorPageFaults"},
	{catalog.ClassKubernetesNode, "diskIoUtilization"},
	{catalog.ClassNodeCluster, "clusterCpuUtilization"},
	{catalog.ClassNodeCluster, "clusterCpuUsageCores"},
	{catalog.ClassNodeCluster, "clusterCpuCapacityCores"},
	{catalog.ClassNodeCluster, "clusterMemoryUtilization"},
	{catalog.ClassNodeCluster, "clusterMemoryUsageBytes"},
	{catalog.ClassNodeCluster, "clusterMemoryCapacityBytes"},
}

func resolver() project.StaticResolver {
	r := project.StaticResolver{
		project.Key(catalog.ClassNodeCluster, "spoke-1"): {ID: "cluster-spoke-1", TypeID: "type-node-cluster"},
	}
	for _, n := range nodes {
		r[project.Key(catalog.ClassKubernetesNode, "spoke-1", n+".spoke-1.example.com")] = project.Resource{ID: "node-" + n, TypeID: "type-k8s-node"}
	}
	return r
}

func engine(t *testing.T, c *catalog.Catalog) *Engine {
	t.Helper()
	fx, err := thanos.LoadFixture(filepath.Join("testdata", "spoke-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{Catalog: c, Querier: fx, Resolver: resolver(), Render: render.Options{SourceBindings: render.LegacyCollectorBindings()}}
}

func defaultCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func id(t *testing.T, c *catalog.Catalog, class, name string) string {
	t.Helper()
	m, ok := c.ByName(class, name)
	if !ok {
		t.Fatalf("no mapping %s/%s", class, name)
	}
	return m.DefinitionID
}

func request(ids ...string) Request {
	return Request{JobID: "job-1", DefinitionIDs: ids, Clusters: []scope.Cluster{{Name: "spoke-1"}}, At: time.Unix(1796072497, 0)}
}

func TestEvaluateTier0(t *testing.T) {
	c := defaultCatalog(t)
	var ids []string
	for _, m := range tier0 {
		ids = append(ids, id(t, c, m.class, m.name))
	}
	res, err := engine(t, c).Evaluate(context.Background(), request(ids...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 0 {
		t.Fatalf("rejections: %+v", res.Rejections)
	}
	// 11 node measures x 5 nodes, 3 per-device/mountpoint measures x 5 nodes x 2, 6 cluster measures.
	if got, want := len(res.Records), 11*5+3*10+6; got != want {
		t.Errorf("records = %d, want %d", got, want)
	}

	byKey := map[string]project.Record{}
	for _, r := range res.Records {
		byKey[r.PerformanceMeasurementDefinitionID+"|"+r.ResourceID] = r
	}
	if r := byKey[id(t, c, catalog.ClassNodeCluster, "clusterCpuCapacityCores")+"|cluster-spoke-1"]; r.MeasurementValue != 132 {
		t.Errorf("clusterCpuCapacityCores = %v, want 132 (24 master + 108 other)", r.MeasurementValue)
	}
	if r := byKey[id(t, c, catalog.ClassKubernetesNode, "cpuUtilization")+"|node-master-0"]; r.MeasurementValue < 14.99 || r.MeasurementValue > 15.01 {
		t.Errorf("cpuUtilization master-0 = %v, want 15 (percent)", r.MeasurementValue)
	}
	dedup := 0
	for _, d := range res.Diagnostics {
		if d.Code == validate.DiagDeduplicated {
			dedup++
		}
	}
	if dedup != 1 {
		t.Errorf("dedup diagnostics = %d, want 1 (cpuUtilization forwarded twice)", dedup)
	}

	golden(t, filepath.Join("testdata", "tier0-records.golden.json"), res.Records)
}

func TestEvaluateRejections(t *testing.T) {
	c := defaultCatalog(t)
	var uwl string
	for _, m := range c.Mappings {
		if m.SourceScopeRequirement != nil && m.SourceScopeRequirement.Channel == uwlChannel {
			uwl = m.DefinitionID
			break
		}
	}
	cases := map[string]Code{
		id(t, c, catalog.ClassNodeCluster, "kubevirt_hco_system_health_status"): CodeDataUnavailable,
		id(t, c, catalog.ClassKubernetesNode, "legacyCapacityPods"):             CodeDisabled,
		uwl: CodeUnresolvedBinding,
		id(t, c, catalog.ClassPhysicalServer, "baremetal_temp_cpu_celsius"):                                             CodeQueryFailed,
		id(t, c, catalog.ClassNodeCluster, "node_namespace_pod_container:container_cpu_usage_seconds_total:sum_rate5m"): CodeUnsupported,
		"not-a-measure": CodeUnknownDefinition,
	}
	var ids []string
	for k := range cases {
		ids = append(ids, k)
	}
	res, err := engine(t, c).Evaluate(context.Background(), request(ids...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 0 {
		t.Errorf("unexpected records: %+v", res.Records)
	}
	got := map[string]Code{}
	for _, r := range res.Rejections {
		got[r.DefinitionID] = r.Code
	}
	for k, want := range cases {
		if got[k] != want {
			t.Errorf("%s: code %q, want %q", k, got[k], want)
		}
	}
}

// Without rosetta's overrides, the catalog's capacity mapping is ambiguous:
// the live series is split by node role, so the PR's own resultHandling
// rule rejects it.
func TestEvaluateCapacityWithoutOverrideIsRejected(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	res, err := engine(t, c).Evaluate(context.Background(), request(id(t, c, catalog.ClassNodeCluster, "clusterCpuCapacityCores")))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeAmbiguousSeries {
		t.Fatalf("rejections = %+v, want one %s", res.Rejections, CodeAmbiguousSeries)
	}
}

func TestEvaluateUnresolvedNodes(t *testing.T) {
	c := defaultCatalog(t)
	e := engine(t, c)
	e.Resolver = project.StaticResolver{}
	res, err := e.Evaluate(context.Background(), request(id(t, c, catalog.ClassKubernetesNode, "numCpu")))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeNoSeriesResolved {
		t.Fatalf("rejections = %+v", res.Rejections)
	}
}

func TestEvaluateEmptyScope(t *testing.T) {
	c := defaultCatalog(t)
	req := request(id(t, c, catalog.ClassKubernetesNode, "numCpu"))
	req.Clusters = nil
	res, err := engine(t, c).Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != CodeEmptyScope {
		t.Fatalf("rejections = %+v", res.Rejections)
	}
}

func TestEvaluateCancelled(t *testing.T) {
	c := defaultCatalog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := engine(t, c).Evaluate(ctx, request(id(t, c, catalog.ClassKubernetesNode, "numCpu"))); err == nil {
		t.Fatal("expected context error")
	}
}

func golden(t *testing.T, path string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if string(got) != string(want) {
		t.Errorf("%s differs; run go test -update and review the diff", path)
	}
}

func nan() float64 {
	zero := 0.0
	return zero / zero
}
