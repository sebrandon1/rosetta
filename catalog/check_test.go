package catalog

import (
	"cmp"
	"slices"
	"testing"
)

func TestCheckEmbedded(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	r := Check(c)
	if r.Definitions != len(c.Definitions) {
		t.Errorf("definitions = %d, want %d", r.Definitions, len(c.Definitions))
	}
	if r.Publishable != 0 {
		t.Errorf("publishable = %d, want 0 for the draft catalog", r.Publishable)
	}
	if r.HasErrors() {
		t.Errorf("embedded catalog has errors: %+v", r.Findings)
	}
	if len(r.Findings) != 46 {
		t.Errorf("findings = %d, want 46 definitions without a unit", len(r.Findings))
	}
	for _, f := range r.Findings {
		if f.Code != FindingMissingRequiredField || f.Severity != SeverityWarning {
			t.Errorf("unexpected finding %+v", f)
		}
		if f.Detail != "measurementUnit is missing" {
			t.Errorf("unexpected detail %q", f.Detail)
		}
	}
	if !slices.IsSortedFunc(r.Findings, func(a, b Finding) int {
		if a.Class != b.Class {
			return cmp.Compare(a.Class, b.Class)
		}
		return cmp.Compare(a.DefinitionID, b.DefinitionID)
	}) {
		t.Error("findings are not sorted by class and definition ID")
	}
}

func TestCheckFindings(t *testing.T) {
	unit := "count"
	seconds := "seconds"
	bytes := "bytes"
	c := &Catalog{
		Definitions: map[string]Definition{
			"ok": {
				ID: "ok", Name: "okMeasure", Class: ClassNodeCluster,
				Unit: &unit, Status: StatusDraftRequiresValidation,
			},
			"no-name": {
				ID: "no-name", Class: ClassNodeCluster,
			},
			"bad-class": {
				ID: "bad-class", Name: "widgetMeasure", Class: "Widget", Unit: &unit,
			},
			"unit-a": {
				ID: "unit-a", Name: "shared", Class: ClassNodeCluster, Unit: &seconds,
			},
			"unit-b": {
				ID: "unit-b", Name: "shared", Class: ClassNodeCluster, Unit: &bytes,
			},
			"publish": {
				ID: "publish", Name: "publishMeasure", Class: ClassNodeCluster, Unit: &unit,
				StandardsValidation: StandardsValidation{
					WG10DictionarySchema: "NOT_VALIDATED",
					CollectionMethods:    "INCOMPLETE",
					Publishable:          true,
				},
			},
			"published": {
				ID: "published", Name: "publishedMeasure", Class: ClassNodeCluster, Unit: &unit,
				Status: StatusValidated,
				StandardsValidation: StandardsValidation{
					WG10DictionarySchema: StatusValidated,
					CollectionMethods:    "COMPLETE",
					Publishable:          true,
				},
			},
			"bad-status": {
				ID: "bad-status", Name: "statusMeasure", Class: ClassNodeCluster,
				Unit: &unit, Status: "FROZEN",
			},
			"unmapped": {
				ID: "unmapped", Name: "unmappedMeasure", Class: ClassNodeCluster, Unit: &unit,
			},
		},
		Mappings: []*Mapping{
			{DefinitionID: "ok", Name: "okMeasure", Class: ClassNodeCluster,
				MeasurementRole: RoleSourceMeasurement,
				DimensionPolicy: &DimensionPolicy{Mode: DimensionModePreserveAll}},
			{DefinitionID: "bad-class", Name: "widgetMeasure", Class: ClassNodeCluster,
				MeasurementRole: "WEIRD",
				DimensionPolicy: &DimensionPolicy{Mode: "FIXED_DIMENSIONS"},
				DimensionLabels: []string{"pod", "pod", ""},
				IdentityLabels:  []string{"pod"}},
			{DefinitionID: "unit-a", Name: "shared", Class: ClassNodeCluster},
			{DefinitionID: "unit-b", Name: "shared", Class: ClassNodeCluster,
				DimensionPolicy: &DimensionPolicy{Mode: DimensionModePreserveAll},
				DimensionLabels: []string{"namespace"}},
			{DefinitionID: "publish", Name: "publishMeasure", Class: ClassNodeCluster},
			{DefinitionID: "published", Name: "publishedMeasure", Class: ClassNodeCluster},
			{DefinitionID: "bad-status", Name: "statusMeasure", Class: ClassNodeCluster},
		},
	}

	r := Check(c)
	if r.Definitions != len(c.Definitions) {
		t.Errorf("definitions = %d, want %d", r.Definitions, len(c.Definitions))
	}
	if r.Publishable != 2 {
		t.Errorf("publishable = %d, want 2", r.Publishable)
	}
	if !r.HasErrors() {
		t.Error("expected error-severity findings")
	}

	want := map[FindingCode]int{
		FindingMissingRequiredField:    2,
		FindingUnknownClass:            1,
		FindingUnknownStatus:           1,
		FindingUnknownMeasureRole:      1,
		FindingUnitConflict:            2,
		FindingUnmappedDefinition:      2,
		FindingClassMismatch:           1,
		FindingDimensionConflict:       5,
		FindingUnknownDimensionMode:    1,
		FindingInconsistentPublishable: 1,
	}
	for code, n := range want {
		if got := countCode(r.Findings, code); got != n {
			t.Errorf("%s findings = %d, want %d", code, got, n)
		}
	}
	if got := findingsFor(r.Findings, "published"); len(got) != 0 {
		t.Errorf("validated publishable definition has findings: %+v", got)
	}
	if sev := severityOf(r.Findings, FindingUnitConflict); sev != SeverityError {
		t.Errorf("unit conflict severity = %q, want ERROR", sev)
	}
}

func countCode(findings []Finding, code FindingCode) int {
	return len(findingsForCode(findings, code))
}

func findingsFor(findings []Finding, id string) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.DefinitionID == id {
			out = append(out, f)
		}
	}
	return out
}

func findingsForCode(findings []Finding, code FindingCode) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.Code == code {
			out = append(out, f)
		}
	}
	return out
}

func severityOf(findings []Finding, code FindingCode) Severity {
	for _, f := range findings {
		if f.Code == code {
			return f.Severity
		}
	}
	return ""
}
