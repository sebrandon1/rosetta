package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeThanos reports every metric as present on spoke-1 only.
func fakeThanos(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"cluster":"spoke-1"},"value":[1,"1"]}]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunSummary(t *testing.T) {
	srv := fakeThanos(t)
	var out bytes.Buffer
	if err := run([]string{"-url", srv.URL, "-clusters", "spoke-1, spoke-2"}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"Lookback: 15m, measures: 308", "PRESENT", "NOT_RUNNABLE  UNRESOLVED_SOURCE_BINDING  41"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestRunJSON(t *testing.T) {
	srv := fakeThanos(t)
	var out bytes.Buffer
	if err := run([]string{"-url", srv.URL, "-clusters", "spoke-1", "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var report struct{ Measures []struct{ Status string } }
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Measures) != 308 {
		t.Errorf("measures = %d, want 308", len(report.Measures))
	}
}

func TestRunNeedsURLAndClusters(t *testing.T) {
	t.Setenv("THANOS_URL", "")
	t.Setenv("CLUSTERS", "")
	if err := run(nil, &bytes.Buffer{}); err == nil {
		t.Error("run without -url and -clusters succeeded")
	}
}

func TestRunErrors(t *testing.T) {
	srv := fakeThanos(t)
	cases := []struct {
		name string
		args []string
	}{
		{"bad flag", []string{"-nope"}},
		{"blank cluster", []string{"-url", srv.URL, "-clusters", "spoke-1,,spoke-2", "-insecure"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := run(tc.args, &bytes.Buffer{}); err == nil {
				t.Errorf("run(%v) succeeded", tc.args)
			}
		})
	}
}
