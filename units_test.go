package rosetta

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/thanos"
	"github.com/sebrandon1/rosetta/validate"
)

// A percent measure evaluated under the percent-to-ratio convention must
// report the converted value and say which unit it carries.
func TestEvaluateAppliesUnitConvention(t *testing.T) {
	c := defaultCatalog(t)
	m := id(t, c, catalog.ClassKubernetesNode, "cpuUtilization")
	if got := c.Unit(mapping(t, c, catalog.ClassKubernetesNode, "cpuUtilization")); got != "percent" {
		t.Fatalf("cpuUtilization unit = %q, want percent", got)
	}

	sample := thanos.Sample{
		Labels:    map[string]string{"cluster": "spoke-1", "instance": "node-1"},
		Value:     42,
		Timestamp: time.Unix(1, 0),
	}
	eng := &Engine{
		Catalog:  c,
		Querier:  stubQuerier{res: thanos.Result{Samples: []thanos.Sample{sample}}},
		Resolver: project.StaticResolver{project.Key(catalog.ClassKubernetesNode, "spoke-1", "node-1"): {ID: "node-1"}},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
		Units:    validate.Options{Convention: validate.ConventionPercentToRatio},
	}
	res, err := eng.Evaluate(context.Background(), request(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 {
		t.Fatalf("records = %d, rejections = %+v", len(res.Records), res.Rejections)
	}
	rec := res.Records[0]
	if rec.MeasurementValue != 0.42 {
		t.Errorf("value = %v, want 0.42", rec.MeasurementValue)
	}
	if got := rec.MeasurementDimensions["unit"]; got != "ratio" {
		t.Errorf("unit dimension = %q, want ratio", got)
	}
	var converted bool
	for _, d := range res.Diagnostics {
		if d.Code == Code(validate.DiagUnitConverted) {
			converted = true
		}
	}
	if !converted {
		t.Errorf("diagnostics = %+v, want %s", res.Diagnostics, validate.DiagUnitConverted)
	}
}

// The default convention must leave values and dimensions untouched.
func TestEvaluateKeepsUnitsByDefault(t *testing.T) {
	c := defaultCatalog(t)
	m := id(t, c, catalog.ClassKubernetesNode, "cpuUtilization")
	sample := thanos.Sample{
		Labels:    map[string]string{"cluster": "spoke-1", "instance": "node-1"},
		Value:     42,
		Timestamp: time.Unix(1, 0),
	}
	eng := &Engine{
		Catalog:  c,
		Querier:  stubQuerier{res: thanos.Result{Samples: []thanos.Sample{sample}}},
		Resolver: project.StaticResolver{project.Key(catalog.ClassKubernetesNode, "spoke-1", "node-1"): {ID: "node-1"}},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	res, err := eng.Evaluate(context.Background(), request(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 || res.Records[0].MeasurementValue != 42 {
		t.Fatalf("records = %+v", res.Records)
	}
	if _, ok := res.Records[0].MeasurementDimensions["unit"]; ok {
		t.Errorf("unexpected unit dimension: %v", res.Records[0].MeasurementDimensions)
	}
}

func mapping(t *testing.T, c *catalog.Catalog, class, name string) *catalog.Mapping {
	t.Helper()
	m, ok := c.ByName(class, name)
	if !ok {
		t.Fatalf("no mapping %s/%s", class, name)
	}
	return m
}
