package render

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/overrides"
	"github.com/sebrandon1/rosetta/scope"
)

var spoke = scope.Cluster{Name: "spoke-1"}

func TestRender(t *testing.T) {
	cases := []struct {
		name string
		m    catalog.Mapping
		opts Options
		want string
	}{
		{"scope", catalog.Mapping{PromQL: "x{${scope}}", IdentityLabels: []string{"cluster"}}, Options{}, `x{cluster="spoke-1"}`},
		{"counter window default", catalog.Mapping{PromQL: "rate(x{${scope}}[${counterWindow}])"}, Options{}, `rate(x{cluster="spoke-1"}[15m])`},
		{"counter window floor", catalog.Mapping{PromQL: "rate(x{${scope}}[${counterWindow}])"}, Options{ForwardInterval: 30 * time.Second}, `rate(x{cluster="spoke-1"}[5m])`},
		{"counter window long", catalog.Mapping{PromQL: "rate(x{${scope}}[${counterWindow}])"}, Options{ForwardInterval: 20 * time.Minute}, `rate(x{cluster="spoke-1"}[1h])`},
		{"verified empty source scope", catalog.Mapping{PromQL: "x{${scope}${sourceScope}}", SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: "metrics_list.yaml"}},
			Options{SourceBindings: LegacyCollectorBindings()}, `x{cluster="spoke-1"}`},
		{"source matchers", catalog.Mapping{PromQL: "x{${scope}${sourceScope}}", SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: "uwl"}},
			Options{SourceBindings: map[string]SourceBinding{"uwl": {Matchers: map[string]string{"source": "uwl", "a": "b"}}}}, `x{cluster="spoke-1",a="b",source="uwl"}`},
		{"sum by override", catalog.Mapping{PromQL: "x{${scope}}", SumBy: []string{"cluster"}}, Options{}, `sum by (cluster) (x{cluster="spoke-1"})`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Render(&tc.m, spoke, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestRenderErrors(t *testing.T) {
	cases := []struct {
		name  string
		m     catalog.Mapping
		scope scope.Cluster
		want  error
	}{
		{"disabled", catalog.Mapping{PromQL: "x", Disabled: "gone"}, spoke, ErrDisabled},
		{"recording rule", catalog.Mapping{PromQL: "x", RecordingRuleRequirement: []byte(`{}`)}, spoke, ErrUnsupported},
		{"bmh scope", catalog.Mapping{PromQL: "x", QueryScopeRequirement: "bmh"}, spoke, ErrUnsupported},
		{"unresolved binding", catalog.Mapping{PromQL: "x{${scope}${sourceScope}}", SourceScopeRequirement: &catalog.SourceScopeRequirement{Channel: "uwl_metrics_list.yaml"}}, spoke, ErrUnresolvedSourceBinding},
		{"unknown variable", catalog.Mapping{PromQL: "x{${scope}}[${step}]"}, spoke, ErrUnsupported},
		{"empty scope", catalog.Mapping{PromQL: "x{${scope}}"}, scope.Cluster{}, scope.ErrEmptyScope},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Render(&tc.m, tc.scope, Options{SourceBindings: LegacyCollectorBindings()})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRenderWholeCatalog renders every mapping in the vendored catalog with
// legacy-collector bindings, and checks each one either renders fully or fails
// for a known, explicit reason.
func TestRenderWholeCatalog(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	ov, err := overrides.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := overrides.Apply(c, ov); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, m := range c.Mappings {
		q, err := Render(m, spoke, Options{SourceBindings: LegacyCollectorBindings()})
		switch {
		case err == nil:
			if strings.Contains(q, "${") {
				t.Errorf("%s: leftover variable in %s", m.Name, q)
			}
			counts["ok"]++
		case errors.Is(err, ErrDisabled):
			counts["disabled"]++
		case errors.Is(err, ErrUnresolvedSourceBinding):
			counts["unresolved"]++
		case errors.Is(err, ErrUnsupported):
			counts["unsupported"]++
		default:
			t.Errorf("%s: unexpected error %v", m.Name, err)
		}
	}
	want := map[string]int{"ok": 257, "disabled": 8, "unresolved": 41, "unsupported": 2}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, counts[k], v, counts)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		15 * time.Minute:        "15m",
		time.Hour:               "1h",
		2 * time.Hour:           "2h",
		90 * time.Second:        "90s",
		1500 * time.Millisecond: "1500ms",
		0:                       "0ms",
		-time.Second:            "-1000ms",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %s, want %s", d, got, want)
		}
	}
}

// With a verified binding for both channels, every user-workload mapping
// renders and carries its matchers.
func TestMCOABindingsRenderUserWorkload(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{SourceBindings: MCOABindings(
		SourceBinding{},
		SourceBinding{Matchers: map[string]string{"prometheus": "user-workload"}},
	)}
	var uwl, platform int
	for _, m := range c.Mappings {
		_, renderErr := Render(m, scope.Cluster{Name: "spoke-1"}, opts)
		req := m.SourceScopeRequirement
		if req == nil {
			continue
		}
		if renderErr != nil {
			// Only the mapping kinds this version refuses are allowed to fail.
			if !errors.Is(renderErr, ErrUnsupported) {
				t.Errorf("%s: %v", m.Name, renderErr)
			}
			continue
		}
		switch req.Channel {
		case ChannelUserWorkload:
			uwl++
		case ChannelPlatformAllowlist:
			platform++
		}
	}
	if uwl != 41 {
		t.Errorf("user-workload mappings rendered = %d, want 41", uwl)
	}
	// 197 platform mappings require the channel; two of them also need
	// recording-rule provenance checks, so they stay unsupported.
	if platform != 195 {
		t.Errorf("platform mappings rendered = %d, want 195", platform)
	}

	m, ok := c.ByName("NodeCluster", "uwl.active_streams_lease:grpc_server_handled_total:sum")
	if !ok {
		t.Fatal("uwl mapping not found")
	}
	q, err := Render(m, scope.Cluster{Name: "spoke-1"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, `prometheus="user-workload"`) {
		t.Errorf("query does not carry the binding: %s", q)
	}
}

// A binding that is missing for a channel must still refuse that channel.
func TestMCOABindingsMissingChannel(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.ByName("NodeCluster", "uwl.active_streams_lease:grpc_server_handled_total:sum")
	if !ok {
		t.Fatal("uwl mapping not found")
	}
	bindings := MCOABindings(SourceBinding{}, SourceBinding{})
	delete(bindings, ChannelUserWorkload)
	if _, err := Render(m, scope.Cluster{Name: "spoke-1"}, Options{SourceBindings: bindings}); !errors.Is(err, ErrUnresolvedSourceBinding) {
		t.Fatalf("err = %v, want ErrUnresolvedSourceBinding", err)
	}
}

func TestPresenceGuard(t *testing.T) {
	cases := []struct {
		window time.Duration
		want   string
	}{
		{5 * time.Minute, `count_over_time((up)[5m:]) > 0`},
		{90 * time.Second, `count_over_time((up)[90s:]) > 0`},
		{time.Hour, `count_over_time((up)[1h:]) > 0`},
		{1500 * time.Millisecond, `count_over_time((up)[1500ms:]) > 0`},
		{0, `count_over_time((up)[5m:]) > 0`},
		{-time.Second, `count_over_time((up)[5m:]) > 0`},
	}
	for _, tc := range cases {
		if got := PresenceGuard("up", tc.window); got != tc.want {
			t.Errorf("PresenceGuard(up, %v) = %q, want %q", tc.window, got, tc.want)
		}
	}
}

func TestRenderPhysicalServerBareMetalHost(t *testing.T) {
	req := "Resolve the requested physical resources first; scope each query to the collecting cluster and a verified BMC/BareMetalHost identity matcher."
	m := &catalog.Mapping{
		Class:                 catalog.ClassPhysicalServer,
		PromQL:                "baremetal_power_status{${scope}}",
		QueryScopeRequirement: req,
	}
	got, err := Render(m, scope.Cluster{Name: "spoke-1"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := `baremetal_power_status{cluster="spoke-1"}`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	m.Class = catalog.ClassNodeCluster
	if _, err := Render(m, scope.Cluster{Name: "spoke-1"}, Options{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("non-physical mapping with a BMH requirement: err = %v, want ErrUnsupported", err)
	}
}
