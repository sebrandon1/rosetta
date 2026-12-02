package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/rosetta/inventory"
)

// fakeThanos answers every query with one series from worker-0 of spoke-1.
func fakeThanos(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"cluster":"spoke-1","instance":"worker-0","clusterID":"nc-1"},"value":[1,"0.5"]}]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeO2IMS serves one spoke with one node that has no inventory resource,
// plus a second NodeCluster with the same name when twin is set.
func fakeO2IMS(t *testing.T, twin bool) *httptest.Server {
	t.Helper()
	ncs := []inventory.NodeCluster{{ID: "nc-1", Name: "spoke-1", TypeID: "nct", ClusterResourceIDs: []string{"cr-1"}}}
	if twin {
		ncs = append(ncs, inventory.NodeCluster{ID: "nc-2", Name: "spoke-1", TypeID: "nct"})
	}
	routes := map[string]any{
		"/" + inventory.ClusterAPIPath + "/nodeClusters":     ncs,
		"/" + inventory.ClusterAPIPath + "/clusterResources": []inventory.ClusterResource{{ID: "cr-1", Name: "worker-0", TypeID: "crt", ResourceID: inventory.NilID}},
		"/" + inventory.InventoryAPIPath + "/resourcePools":  []inventory.ResourcePool{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunSummary(t *testing.T) {
	th, o2 := fakeThanos(t), fakeO2IMS(t, false)
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-thanos-url", th.URL, "-o2ims-url", o2.URL, "-physical"}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{
		"NodeCluster     6",
		"KubernetesNode  14",
		"duplicated names: none",
		"clusterID cross-check: ",
		"0 mismatched",
		"PhysicalServer  spoke-1",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestRunDuplicateClusterName(t *testing.T) {
	th, o2 := fakeThanos(t), fakeO2IMS(t, true)
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-thanos-url", th.URL, "-o2ims-url", o2.URL, "-clusters", "spoke-1, spoke-1"}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"duplicated names: spoke-1 (2)", "RESOLVER_FAILED", "nc-1, nc-2"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestRunErrors(t *testing.T) {
	th := fakeThanos(t)
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[]`)) }))
	t.Cleanup(empty.Close)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(down.Close)
	t.Setenv("THANOS_URL", "")
	t.Setenv("O2IMS_URL", "")
	cases := map[string][]string{
		"no urls":          nil,
		"bad flag":         {"-nope"},
		"inventory error":  {"-thanos-url", th.URL, "-o2ims-url", down.URL, "-insecure"},
		"no node clusters": {"-thanos-url", th.URL, "-o2ims-url", empty.URL},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			if err := run(context.Background(), args, &bytes.Buffer{}); err == nil {
				t.Errorf("run(%v) succeeded", args)
			}
		})
	}
}
