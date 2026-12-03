package render

import (
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
)

func TestCheckRateWindows(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		interval time.Duration
		want     int
	}{
		{"short rate", "rate(http_requests_total[5m])", 5 * time.Minute, 1},
		{"exactly twice", "rate(http_requests_total[10m])", 5 * time.Minute, 0},
		{"long rate", "rate(http_requests_total[15m])", 5 * time.Minute, 0},
		{"short irate", "irate(node_cpu_seconds_total[1m])", 5 * time.Minute, 1},
		{"increase", "increase(errors_total[2m])", 5 * time.Minute, 1},
		{"delta", "delta(temperature[30s])", time.Minute, 1},
		{"wrapped", "sum by (cluster) (rate(requests_total[2m]))", 5 * time.Minute, 1},
		{"quantile", "histogram_quantile(0.9, rate(bucket[1m]))", 5 * time.Minute, 1},
		{"compound duration", "rate(counter[1h30m])", 5 * time.Minute, 0},
		{"milliseconds", "rate(counter[500ms])", time.Minute, 1},
		{"subquery step", "rate(counter[1m:30s])", 5 * time.Minute, 1},
		{"not a rate function", "max_over_time(gauge[1m])", 5 * time.Minute, 0},
		{"unparseable window", "rate(counter[$window])", 5 * time.Minute, 0},
		{"default interval", "rate(counter[9m])", 0, 1},
		{"no window", "rate(counter)", 5 * time.Minute, 0},
		{"unterminated range", "rate(counter[1m", 5 * time.Minute, 0},
		{"unterminated call", "rate(counter[1m]", 5 * time.Minute, 1},
		{"missing close", "rate(counter", 5 * time.Minute, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckRateWindows(tc.query, tc.interval)
			if len(got) != tc.want {
				t.Fatalf("findings = %d, want %d (%+v)", len(got), tc.want, got)
			}
		})
	}
}

func TestCheckRateWindowsReportsValues(t *testing.T) {
	got := CheckRateWindows("irate(counter[2m])", 5*time.Minute)
	if len(got) != 1 {
		t.Fatalf("findings = %d, want 1", len(got))
	}
	if got[0].Function != "irate" || got[0].Window != 2*time.Minute || got[0].Minimum != 10*time.Minute {
		t.Errorf("finding = %+v", got[0])
	}
}

func TestParseWindow(t *testing.T) {
	valid := map[string]time.Duration{
		"500ms": 500 * time.Millisecond,
		"30s":   30 * time.Second,
		"5m":    5 * time.Minute,
		"1h":    time.Hour,
		"1d":    24 * time.Hour,
		"1w":    7 * 24 * time.Hour,
		"1y":    365 * 24 * time.Hour,
		"1h30m": 90 * time.Minute,
	}
	for spec, want := range valid {
		got, err := parseWindow(spec)
		if err != nil || got != want {
			t.Errorf("parseWindow(%q) = %v, %v; want %v", spec, got, err, want)
		}
	}
	for _, spec := range []string{"", "m", "5x", "5", "5m-"} {
		if _, err := parseWindow(spec); err == nil {
			t.Errorf("parseWindow(%q) succeeded, want error", spec)
		}
	}
}

func TestCheckCatalogRateWindows(t *testing.T) {
	c := &catalog.Catalog{Mappings: []*catalog.Mapping{
		{DefinitionID: "short", Name: "short", Class: catalog.ClassNodeCluster,
			SourceChannel: ChannelPlatformAllowlist, PromQL: "rate(counter_total[1m])"},
		{DefinitionID: "long", Name: "long", Class: catalog.ClassNodeCluster,
			SourceChannel: ChannelPlatformAllowlist, PromQL: "rate(counter_total[15m])"},
		{DefinitionID: "unrenderable", Name: "unrenderable", Class: catalog.ClassNodeCluster,
			SourceChannel:          ChannelUserWorkload,
			SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: ChannelUserWorkload},
			PromQL:                 "rate(counter_total[1m])"},
	}}
	opts := Options{SourceBindings: LegacyCollectorBindings()}
	got := CheckCatalogRateWindows(c, opts)
	if len(got) != 1 || got[0].DefinitionID != "short" {
		t.Fatalf("findings = %+v, want only the short mapping", got)
	}

	embedded, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := CheckCatalogRateWindows(embedded, opts); len(got) != 0 {
		t.Errorf("embedded catalog has short windows: %+v", got)
	}
}
