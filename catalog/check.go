package catalog

import (
	"cmp"
	"fmt"
	"slices"
)

// Measurement roles a mapping can declare.
const (
	RoleSourceMeasurement = "SOURCE_MEASUREMENT"
	RoleContextIndicator  = "CONTEXT_INDICATOR"
)

// Dictionary status values.
const (
	StatusDraftRequiresValidation = "DRAFT_REQUIRES_VALIDATION"
	StatusValidated               = "VALIDATED"
)

// Severity classifies a quality finding. Errors are contradictions that make
// a definition unusable as published metadata; warnings are missing or
// incomplete metadata that evaluation can still survive.
type Severity string

// Severity levels.
const (
	SeverityError   Severity = "ERROR"
	SeverityWarning Severity = "WARNING"
)

// FindingCode names a catalog quality rule.
type FindingCode string

// Finding codes.
const (
	FindingMissingRequiredField    FindingCode = "MISSING_REQUIRED_FIELD"
	FindingUnknownClass            FindingCode = "UNKNOWN_MEASURE_CLASS"
	FindingUnknownStatus           FindingCode = "UNKNOWN_DICTIONARY_STATUS"
	FindingUnknownMeasureRole      FindingCode = "UNKNOWN_MEASURE_SET_ROLE"
	FindingUnitConflict            FindingCode = "UNIT_CONFLICT"
	FindingUnmappedDefinition      FindingCode = "UNMAPPED_DEFINITION"
	FindingClassMismatch           FindingCode = "CLASS_MISMATCH"
	FindingDimensionConflict       FindingCode = "DIMENSION_CONFLICT"
	FindingUnknownDimensionMode    FindingCode = "UNKNOWN_DIMENSION_POLICY"
	FindingInconsistentPublishable FindingCode = "INCONSISTENT_PUBLISHABLE_FLAG"
)

// Finding is one result of Check.
type Finding struct {
	DefinitionID string      `json:"performanceMeasureDefinitionId,omitempty"`
	Name         string      `json:"measurementName,omitempty"`
	Class        string      `json:"measureObjectClass,omitempty"`
	Code         FindingCode `json:"code"`
	Severity     Severity    `json:"severity"`
	Detail       string      `json:"detail"`
}

// Report is the outcome of Check. Publishable counts the definitions whose
// dictionary marks them publishable.
type Report struct {
	Definitions int       `json:"definitions"`
	Publishable int       `json:"publishable"`
	Findings    []Finding `json:"findings"`
}

// HasErrors reports whether any finding is an error.
func (r Report) HasErrors() bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool {
		return f.Severity == SeverityError
	})
}

// Check validates the catalog's definitions and mappings and returns findings
// instead of failing the load, so an experiment can proceed with a partially
// valid catalog. Checks cover required fields, unit agreement for a measure
// name, measure-set roles, mapping/definition class agreement, dimension
// policy consistency, and whether the publishable flags are self-consistent.
func Check(c *Catalog) Report {
	report := Report{Definitions: len(c.Definitions)}
	findings := make([]Finding, 0)
	add := func(def Definition, code FindingCode, severity Severity, format string, args ...any) {
		findings = append(findings, Finding{
			DefinitionID: def.ID,
			Name:         def.Name,
			Class:        def.Class,
			Code:         code,
			Severity:     severity,
			Detail:       fmt.Sprintf(format, args...),
		})
	}

	mapped := make(map[string]*Mapping, len(c.Mappings))
	for _, m := range c.Mappings {
		mapped[m.DefinitionID] = m
	}

	units := make(map[string][]string)
	for _, def := range c.Definitions {
		if def.StandardsValidation.Publishable {
			report.Publishable++
		}
		if def.Name == "" {
			add(def, FindingMissingRequiredField, SeverityError, "measurementName is empty")
		}
		if !knownClass(def.Class) {
			add(def, FindingUnknownClass, SeverityError, "unknown measure object class %q", def.Class)
		}
		if def.Unit == nil {
			add(def, FindingMissingRequiredField, SeverityWarning, "measurementUnit is missing")
		}
		if def.Status != "" && def.Status != StatusDraftRequiresValidation && def.Status != StatusValidated {
			add(def, FindingUnknownStatus, SeverityWarning, "unknown dictionary status %q", def.Status)
		}
		if def.StandardsValidation.Publishable &&
			(def.StandardsValidation.WG10DictionarySchema != StatusValidated ||
				def.StandardsValidation.CollectionMethods != "COMPLETE") {
			add(def, FindingInconsistentPublishable, SeverityError,
				"publishable is true but schema=%q methods=%q",
				def.StandardsValidation.WG10DictionarySchema,
				def.StandardsValidation.CollectionMethods)
		}
		if def.Name != "" && def.Unit != nil {
			units[def.Name] = append(units[def.Name], *def.Unit)
		}

		m, ok := mapped[def.ID]
		if !ok {
			add(def, FindingUnmappedDefinition, SeverityWarning, "definition has no mapping")
			continue
		}
		checkMapping(def, m, add)
	}

	for name, list := range units {
		distinct := slices.Compact(slices.Sorted(slices.Values(list)))
		if len(distinct) < 2 {
			continue
		}
		for _, def := range c.Definitions {
			if def.Name != name {
				continue
			}
			add(def, FindingUnitConflict, SeverityError,
				"measure %q declares units %v", name, distinct)
		}
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		if a.Class != b.Class {
			return cmp.Compare(a.Class, b.Class)
		}
		if a.DefinitionID != b.DefinitionID {
			return cmp.Compare(a.DefinitionID, b.DefinitionID)
		}
		if a.Code != b.Code {
			return cmp.Compare(a.Code, b.Code)
		}
		return cmp.Compare(a.Detail, b.Detail)
	})
	report.Findings = findings
	return report
}

func checkMapping(def Definition, m *Mapping, add func(Definition, FindingCode, Severity, string, ...any)) {
	if m.Class != def.Class {
		add(def, FindingClassMismatch, SeverityError,
			"mapping class %q does not match definition class %q", m.Class, def.Class)
	}
	switch m.MeasurementRole {
	case "", RoleSourceMeasurement, RoleContextIndicator:
	default:
		add(def, FindingUnknownMeasureRole, SeverityWarning,
			"unknown measurementRole %q", m.MeasurementRole)
	}
	if m.DimensionPolicy != nil && m.DimensionPolicy.Mode != DimensionModePreserveAll {
		add(def, FindingUnknownDimensionMode, SeverityWarning,
			"unknown dimension policy mode %q", m.DimensionPolicy.Mode)
	}
	if m.DimensionPolicy != nil && m.DimensionPolicy.Mode == DimensionModePreserveAll &&
		len(m.DimensionLabels) > 0 {
		add(def, FindingDimensionConflict, SeverityWarning,
			"preserve-all policy also declares fixed dimensions %v", m.DimensionLabels)
	}
	seen := make(map[string]bool, len(m.DimensionLabels))
	for _, label := range m.DimensionLabels {
		if label == "" {
			add(def, FindingDimensionConflict, SeverityWarning, "blank dimension label")
			continue
		}
		if seen[label] {
			add(def, FindingDimensionConflict, SeverityWarning, "duplicate dimension label %q", label)
		}
		seen[label] = true
		if slices.Contains(m.IdentityLabels, label) {
			add(def, FindingDimensionConflict, SeverityWarning,
				"dimension %q is also a resource identity label", label)
		}
	}
}

func knownClass(class string) bool {
	switch class {
	case ClassNodeCluster, ClassKubernetesNode, ClassPhysicalServer:
		return true
	default:
		return false
	}
}
