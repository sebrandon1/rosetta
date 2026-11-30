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
	want := map[string]int{"ok": 250, "disabled": 8, "unresolved": 41, "unsupported": 9}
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
		90 * time.Second:        "90s",
		1500 * time.Millisecond: "1500ms",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %s, want %s", d, got, want)
		}
	}
}
