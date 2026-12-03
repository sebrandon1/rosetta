package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/go-toolbox/retry"
	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
)

const testToken = "test-token"

// Inventory shaped like the lab hub's, with synthetic names and IDs: one
// spoke with three nodes, one of them hardware-provisioned, a spoke whose
// name is duplicated, and a hub with no cluster resources.
var (
	nodeClusters = []NodeCluster{
		{ID: "nc-spoke-1", Name: "spoke-1", TypeID: "nct-spoke", ClusterResourceIDs: []string{"cr-m0", "cr-w0", "cr-w1", "cr-w2", "cr-dup-a", "cr-dup-b"}},
		{ID: "nc-hub", Name: "local-cluster", TypeID: "nct-hub", ClusterResourceIDs: []string{}},
		{ID: "nc-twin-a", Name: "twin", TypeID: "nct-spoke"},
		{ID: "nc-twin-b", Name: "twin", TypeID: "nct-spoke"},
	}
	clusterResources = []ClusterResource{
		{ID: "cr-m0", Name: "master-0.example.test", TypeID: "crt-master", ResourceID: "res-server-0"},
		{ID: "cr-w0", Name: "worker-0.example.test", TypeID: "crt-worker", ResourceID: NilID},
		{ID: "cr-w1", Name: "worker-1.example.test", TypeID: "crt-worker", ResourceID: "res-shared"},
		{ID: "cr-w2", Name: "worker-2.example.test", TypeID: "crt-worker", ResourceID: "res-in-no-pool"},
		{ID: "cr-dup-a", Name: "dup.example.test", TypeID: "crt-worker", ResourceID: "res-shared"},
		{ID: "cr-dup-b", Name: "dup.example.test", TypeID: "crt-worker", ResourceID: ""},
		{ID: "cr-other", Name: "master-0.example.test", TypeID: "crt-master", ResourceID: "res-other"},
	}
	pools     = []ResourcePool{{ID: "pool-a"}, {ID: "pool-b"}}
	resources = map[string][]Resource{
		"pool-a": {{ID: "res-server-0", TypeID: "rt-server", Name: "bmh-master-0"}},
		"pool-b": {
			{ID: "res-shared", TypeID: "rt-server"},
			{ID: "res-dup-a", TypeID: "rt-server", Name: "bmh-dup"},
			{ID: "res-dup-b", TypeID: "rt-server", Name: "bmh-dup"},
		},
	}
)

// fakeAPI serves the inventory JSON and counts requests per path.
type fakeAPI struct {
	*httptest.Server
	mu    sync.Mutex
	calls map[string]int
	fail  map[string]int // path -> status to return
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{calls: map[string]int{}, fail: map[string]int{}}
	routes := map[string]any{
		"/" + ClusterAPIPath + "/nodeClusters":     nodeClusters,
		"/" + ClusterAPIPath + "/clusterResources": clusterResources,
		"/" + InventoryAPIPath + "/resourcePools":  pools,
	}
	for p, res := range resources {
		routes["/"+InventoryAPIPath+"/resourcePools/"+p+"/resources"] = res
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls[r.URL.Path]++
		status := f.fail[r.URL.Path]
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeAPI) client() *Client {
	return &Client{BaseURL: f.URL, Token: testToken, Retry: []retry.HTTPOption{retry.WithMaxAttempts(1)}}
}

func TestResolve(t *testing.T) {
	api := newFakeAPI(t)
	r := &Resolver{Lister: api.client()}
	cases := []struct {
		name    string
		class   string
		id      map[string]string
		want    project.Resource
		wantOK  bool
		wantErr error
	}{
		{"cluster", catalog.ClassNodeCluster, map[string]string{"cluster": "spoke-1"}, project.Resource{ID: "nc-spoke-1", TypeID: "nct-spoke"}, true, nil},
		{"hub cluster", catalog.ClassNodeCluster, map[string]string{"cluster": "local-cluster"}, project.Resource{ID: "nc-hub", TypeID: "nct-hub"}, true, nil},
		{"unknown cluster", catalog.ClassNodeCluster, map[string]string{"cluster": "nope"}, project.Resource{}, false, nil},
		{"no cluster label", catalog.ClassNodeCluster, map[string]string{}, project.Resource{}, false, nil},
		{"duplicate cluster name", catalog.ClassNodeCluster, map[string]string{"cluster": "twin"}, project.Resource{}, false, ErrAmbiguous},
		{"node by instance", catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "worker-0.example.test"}, project.Resource{ID: "cr-w0", TypeID: "crt-worker"}, true, nil},
		{"node by node label", catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "node": "master-0.example.test"}, project.Resource{ID: "cr-m0", TypeID: "crt-master"}, true, nil},
		{"node outside cluster", catalog.ClassKubernetesNode, map[string]string{"cluster": "local-cluster", "instance": "master-0.example.test"}, project.Resource{}, false, nil},
		{"unknown node", catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "worker-9"}, project.Resource{}, false, nil},
		{"no node label", catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1"}, project.Resource{}, false, nil},
		{"duplicate node name", catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "dup.example.test"}, project.Resource{}, false, ErrAmbiguous},
		{"server", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "master-0.example.test"}, project.Resource{ID: "res-server-0", TypeID: "rt-server"}, true, nil},
		{"server nil resourceId", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "worker-0.example.test"}, project.Resource{}, false, nil},
		{"server shared resourceId", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "worker-1.example.test"}, project.Resource{}, false, nil},
		{"server resource in no pool", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "worker-2.example.test"}, project.Resource{}, false, nil},
		{"server unknown node", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "worker-9"}, project.Resource{}, false, nil},
		{"unknown class", "Rack", map[string]string{"cluster": "spoke-1"}, project.Resource{}, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := r.Resolve(context.Background(), tc.class, tc.id)
			if !errors.Is(err, tc.wantErr) || (err != nil) != (tc.wantErr != nil) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("Resolve = %+v, %v; want %+v, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
	// Every list was fetched once for all cases.
	if n := api.total(); n != 5 {
		t.Errorf("requests = %d, want 5 (2 cluster lists, pools, 2 pool resource lists): %v", n, api.calls)
	}
}

func TestResolveErrorNamesBothIDs(t *testing.T) {
	r := &Resolver{Lister: newFakeAPI(t).client()}
	_, _, err := r.Resolve(context.Background(), catalog.ClassNodeCluster, map[string]string{"cluster": "twin"})
	if err == nil || !strings.Contains(err.Error(), "nc-twin-a") || !strings.Contains(err.Error(), "nc-twin-b") {
		t.Errorf("err = %v, want both NodeCluster IDs", err)
	}
	_, _, err = r.Resolve(context.Background(), catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "dup.example.test"})
	if err == nil || !strings.Contains(err.Error(), "cr-dup-a") || !strings.Contains(err.Error(), "cr-dup-b") {
		t.Errorf("err = %v, want both ClusterResource IDs", err)
	}
}

func TestResolveClusterIDCrossCheck(t *testing.T) {
	r := &Resolver{Lister: newFakeAPI(t).client()}
	ctx := context.Background()
	if _, ok, err := r.Resolve(ctx, catalog.ClassNodeCluster, map[string]string{"cluster": "spoke-1", "clusterID": "nc-spoke-1"}); !ok || err != nil {
		t.Fatalf("matching clusterID: ok=%v err=%v", ok, err)
	}
	if _, ok, err := r.Resolve(ctx, catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "worker-0.example.test", "clusterID": "other"}); ok || err != nil {
		t.Fatalf("mismatched clusterID: ok=%v err=%v, want unresolved", ok, err)
	}
	if _, ok, _ := r.Resolve(ctx, catalog.ClassNodeCluster, map[string]string{"cluster": "nope", "clusterID": "x"}); ok {
		t.Fatal("unknown cluster resolved")
	}
	if got, want := r.Stats(), (Stats{ClusterIDChecked: 2, ClusterIDMismatched: 1}); got != want {
		t.Errorf("Stats = %+v, want %+v", got, want)
	}
}

func TestResolveBareMetalHost(t *testing.T) {
	api := newFakeAPI(t)
	r := &Resolver{Lister: api.client()}
	ctx := context.Background()

	res, ok, err := r.Resolve(ctx, catalog.ClassPhysicalServer, map[string]string{
		"cluster": "spoke-1", catalog.PhysicalServerIdentityLabel: "openshift-machine-api~bmh-master-0",
	})
	if err != nil || !ok || res.ID != "res-server-0" || res.TypeID != "rt-server" {
		t.Fatalf("res = %+v, ok = %v, err = %v; want res-server-0", res, ok, err)
	}

	if _, ok, err := r.Resolve(ctx, catalog.ClassPhysicalServer, map[string]string{
		"cluster": "spoke-1", catalog.PhysicalServerIdentityLabel: "openshift-machine-api~missing",
	}); err != nil || ok {
		t.Fatalf("missing host: ok = %v, err = %v; want unresolved", ok, err)
	}
	if _, ok, err := r.Resolve(ctx, catalog.ClassPhysicalServer, map[string]string{
		"cluster": "spoke-1", catalog.PhysicalServerIdentityLabel: "bmh-master-0",
	}); err != nil || !ok {
		t.Fatalf("identity without a namespace: ok = %v, err = %v; want resolved", ok, err)
	}
	if _, ok, err := r.Resolve(ctx, catalog.ClassPhysicalServer, map[string]string{
		"cluster": "spoke-1", catalog.PhysicalServerIdentityLabel: "ns~bmh-dup",
	}); err != nil || ok {
		t.Fatalf("ambiguous host: ok = %v, err = %v; want unresolved", ok, err)
	}

	stats := r.Stats()
	if stats.BareMetalHostResolved != 2 || stats.BareMetalHostUnresolved != 2 {
		t.Errorf("stats = %+v, want two resolved and two unresolved", stats)
	}
}

func TestResolverCacheTTL(t *testing.T) {
	api := newFakeAPI(t)
	now := time.Unix(1000, 0)
	r := &Resolver{Lister: api.client(), TTL: time.Minute, Now: func() time.Time { return now }}
	id := map[string]string{"cluster": "spoke-1"}
	for range 10 {
		if _, ok, err := r.Resolve(context.Background(), catalog.ClassNodeCluster, id); !ok || err != nil {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	}
	if n := api.total(); n != 2 {
		t.Fatalf("requests after 10 resolves = %d, want 2", n)
	}
	now = now.Add(time.Minute)
	if _, _, err := r.Resolve(context.Background(), catalog.ClassNodeCluster, id); err != nil {
		t.Fatal(err)
	}
	if n := api.total(); n != 4 {
		t.Errorf("requests after TTL = %d, want 4", n)
	}
}

func TestResolverConcurrent(t *testing.T) {
	api := newFakeAPI(t)
	r := &Resolver{Lister: api.client()}
	var wg sync.WaitGroup
	var resolved atomic.Int64
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			class, id := catalog.ClassKubernetesNode, map[string]string{"cluster": "spoke-1", "instance": "worker-0.example.test"}
			if i%2 == 0 {
				class, id = catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "master-0.example.test"}
			}
			if _, ok, err := r.Resolve(context.Background(), class, id); ok && err == nil {
				resolved.Add(1)
			}
		}()
	}
	wg.Wait()
	if resolved.Load() != 64 {
		t.Errorf("resolved = %d, want 64", resolved.Load())
	}
	if n := api.total(); n != 5 {
		t.Errorf("requests = %d, want 5", n)
	}
}

func TestResolverListErrors(t *testing.T) {
	cases := []struct {
		path  string
		class string
		id    map[string]string
	}{
		{"/" + ClusterAPIPath + "/nodeClusters", catalog.ClassNodeCluster, map[string]string{"cluster": "spoke-1"}},
		{"/" + ClusterAPIPath + "/clusterResources", catalog.ClassNodeCluster, map[string]string{"cluster": "spoke-1"}},
		{"/" + InventoryAPIPath + "/resourcePools", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "master-0.example.test"}},
		{"/" + InventoryAPIPath + "/resourcePools/pool-b/resources", catalog.ClassPhysicalServer, map[string]string{"cluster": "spoke-1", "instance": "master-0.example.test"}},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			api := newFakeAPI(t)
			api.fail[tc.path] = http.StatusInternalServerError
			r := &Resolver{Lister: api.client()}
			if _, ok, err := r.Resolve(context.Background(), tc.class, tc.id); err == nil || ok {
				t.Errorf("ok=%v err=%v, want an error", ok, err)
			}
		})
	}
}

func TestClient(t *testing.T) {
	api := newFakeAPI(t)
	ctx := context.Background()

	c := api.client()
	c.Token = "wrong"
	if _, err := c.NodeClusters(ctx); err == nil {
		t.Error("bad token: no error")
	}

	// The inventory API can live at its own base URL.
	c = api.client()
	c.BaseURL = "http://127.0.0.1:1"
	c.InventoryBaseURL = api.URL
	if p, err := c.ResourcePools(ctx); err != nil || len(p) != 2 {
		t.Errorf("ResourcePools via InventoryBaseURL = %v, %v", p, err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"not":"an array"}`)) }))
	t.Cleanup(bad.Close)
	if _, err := (&Client{BaseURL: bad.URL}).ClusterResources(ctx); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("non-array body: err = %v, want decode error", err)
	}

	if _, err := (&Client{BaseURL: "://bad"}).NodeClusters(ctx); err == nil {
		t.Error("bad URL: no error")
	}

	nc := NewClient(api.URL, testToken, httpx.Options{})
	if got, err := nc.NodeClusters(ctx); err != nil || len(got) != len(nodeClusters) {
		t.Errorf("NewClient NodeClusters = %d, %v", len(got), err)
	}
}
