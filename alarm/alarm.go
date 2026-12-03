// Package alarm turns rosetta's rejection and diagnostic codes into alarm
// definitions and payloads. A permanent condition clears the alarm (the
// measure is rejected at job creation); a transient one raises it.
package alarm

import (
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/validate"
)

// Severity is an alarm severity.
type Severity string

// Severity levels.
const (
	SeverityCritical Severity = "CRITICAL"
	SeverityMajor    Severity = "MAJOR"
	SeverityMinor    Severity = "MINOR"
	SeverityWarning  Severity = "WARNING"
)

// Action says whether an alarm is raised or cleared.
type Action string

// Alarm actions.
const (
	ActionRaise Action = "RAISE"
	ActionClear Action = "CLEAR"
)

// Definition is the alarm a code maps to.
type Definition struct {
	Code          rosetta.Code `json:"code"`
	Severity      Severity     `json:"severity"`
	ProbableCause string       `json:"probableCause"`
	Message       string       `json:"message"`
	// Permanent means the cause is a catalog, request or configuration defect
	// and does not clear on its own; such a code clears rather than raises.
	Permanent bool `json:"permanent"`
}

// ActionFor returns the alarm action a code implies.
func (d Definition) ActionFor() Action {
	if d.Permanent {
		return ActionClear
	}
	return ActionRaise
}

// Payload is one alarm event for an alarms consumer.
type Payload struct {
	Code          string    `json:"code"`
	Severity      Severity  `json:"severity"`
	ProbableCause string    `json:"probableCause"`
	Message       string    `json:"message"`
	Action        Action    `json:"action"`
	DefinitionID  string    `json:"performanceMeasureDefinitionId,omitempty"`
	Cluster       string    `json:"cluster,omitempty"`
	JobID         string    `json:"performanceMeasurementJobId,omitempty"`
	Detail        string    `json:"detail,omitempty"`
	At            time.Time `json:"at"`
}

// Definitions maps every rejection and diagnostic code to its alarm.
var Definitions = map[rosetta.Code]Definition{
	rosetta.CodeDataUnavailable: {
		Code: rosetta.CodeDataUnavailable, Severity: SeverityMinor,
		ProbableCause: "measurement data absent for the interval",
		Message:       "No series were returned for this measure; the feature may be unused or the exporter idle.",
	},
	rosetta.CodeAmbiguousSeries: {
		Code: rosetta.CodeAmbiguousSeries, Severity: SeverityMajor,
		ProbableCause: "multiple series per identity with differing values",
		Message:       "Several series matched one resource with different values; add a source filter or aggregation override.",
	},
	rosetta.CodeDisabled: {
		Code: rosetta.CodeDisabled, Severity: SeverityWarning,
		ProbableCause: "mapping disabled by override",
		Message:       "The catalog override disables this mapping, for example because the metric was removed upstream.",
		Permanent:     true,
	},
	rosetta.CodeUnsupported: {
		Code: rosetta.CodeUnsupported, Severity: SeverityWarning,
		ProbableCause: "translation step not implemented or not verified",
		Message:       "This mapping needs a translation step this version does not provide.",
		Permanent:     true,
	},
	rosetta.CodeUnresolvedBinding: {
		Code: rosetta.CodeUnresolvedBinding, Severity: SeverityWarning,
		ProbableCause: "source binding for the channel not verified",
		Message:       "The mapping's source channel has no verified matchers, so the mapping is refused.",
		Permanent:     true,
	},
	rosetta.CodeEmptyScope: {
		Code: rosetta.CodeEmptyScope, Severity: SeverityMajor,
		ProbableCause: "request or inventory scope resolved to nothing",
		Message:       "No cluster or node is in scope; rosetta never issues an unbounded query.",
	},
	rosetta.CodeQueryFailed: {
		Code: rosetta.CodeQueryFailed, Severity: SeverityCritical,
		ProbableCause: "query backend error or invalid query",
		Message:       "Thanos returned an error after retries; a persistent failure points at the query service or configuration.",
	},
	rosetta.CodeUnknownDefinition: {
		Code: rosetta.CodeUnknownDefinition, Severity: SeverityWarning,
		ProbableCause: "requested definition not in the catalog",
		Message:       "The requested measure definition does not exist in this catalog.",
		Permanent:     true,
	},
	rosetta.CodeResolverFailed: {
		Code: rosetta.CodeResolverFailed, Severity: SeverityCritical,
		ProbableCause: "inventory lookup failed",
		Message:       "The inventory API returned an error; records cannot be attributed to resources.",
	},
	rosetta.CodeNoSeriesResolved: {
		Code: rosetta.CodeNoSeriesResolved, Severity: SeverityMajor,
		ProbableCause: "series did not match any inventory resource",
		Message:       "Series were returned but none matched an inventory resource; check the identity join.",
	},
	rosetta.CodeQueryWarning: {
		Code: rosetta.CodeQueryWarning, Severity: SeverityWarning,
		ProbableCause: "partial or degraded query response",
		Message:       "The query returned warnings, for example a partial response or a down store.",
	},
	rosetta.CodeUnresolvedIdentity: {
		Code: rosetta.CodeUnresolvedIdentity, Severity: SeverityMinor,
		ProbableCause: "series identity not present in the inventory",
		Message:       "One series could not be attributed to a resource and was omitted from the report.",
	},
	rosetta.CodeIdentityAggregation: {
		Code: rosetta.CodeIdentityAggregation, Severity: SeverityWarning,
		ProbableCause: "outermost aggregation drops a resource identity label",
		Message:       "The mapping groups away an identity label, so several series can collapse into one resource or duplicate records.",
	},
	rosetta.CodeSampleTimeUnavailable: {
		Code: rosetta.CodeSampleTimeUnavailable, Severity: SeverityWarning,
		ProbableCause: "source sample time could not be recovered",
		Message:       "The range read for the source sample time failed or is unsupported; records carry only the collection time.",
	},
	rosetta.CodeDuplicateSample: {
		Code: rosetta.CodeDuplicateSample, Severity: SeverityWarning,
		ProbableCause: "tick repeated the previous source sample",
		Message:       "All records repeated the source sample from the previous evaluation, so this tick produced none.",
	},
	rosetta.CodeInputTimeSkew: {
		Code: rosetta.CodeInputTimeSkew, Severity: SeverityWarning,
		ProbableCause: "multi-input samples are not time-coherent",
		Message:       "The latest samples of a multi-input formula are farther apart than the tolerance; the result may be invalid.",
	},
	validate.DiagNonFinite: {
		Code: validate.DiagNonFinite, Severity: SeverityMajor,
		ProbableCause: "NaN or infinite measurement value",
		Message:       "A sample was not finite and was dropped; all such samples make the measure unavailable.",
	},
	validate.DiagMissingID: {
		Code: validate.DiagMissingID, Severity: SeverityMajor,
		ProbableCause: "series lacks an identity label",
		Message:       "The series cannot be attributed because a required identity label is missing.",
	},
	validate.DiagDeduplicated: {
		Code: validate.DiagDeduplicated, Severity: SeverityWarning,
		ProbableCause: "same series forwarded twice with equal values",
		Message:       "Duplicate copies of a series were merged; this is informational.",
	},
	validate.DiagOutOfRange: {
		Code: validate.DiagOutOfRange, Severity: SeverityWarning,
		ProbableCause: "value outside the plausible range for its unit",
		Message:       "The record is reported with isSuspect set; check the unit and the source.",
	},
	validate.DiagPercentAsRatio: {
		Code: validate.DiagPercentAsRatio, Severity: SeverityWarning,
		ProbableCause: "percent measure holding ratio values",
		Message:       "All values are at most 1 for a percent unit; the source or catalog unit is probably wrong.",
	},
	validate.DiagUnitConverted: {
		Code: validate.DiagUnitConverted, Severity: SeverityWarning,
		ProbableCause: "unit conversion applied",
		Message:       "Percent and ratio were converted by request; the record carries the resulting unit.",
	},
}

// FromCode returns the payload for a code. The second result is false when the
// code has no definition, which the coverage test prevents for built-in codes.
func FromCode(code rosetta.Code, at time.Time) (Payload, bool) {
	d, ok := Definitions[code]
	if !ok {
		return Payload{}, false
	}
	return Payload{
		Code:          string(d.Code),
		Severity:      d.Severity,
		ProbableCause: d.ProbableCause,
		Message:       d.Message,
		Action:        d.ActionFor(),
		At:            at,
	}, true
}

// FromOutcome returns one payload for every rejection and diagnostic in o.
func FromOutcome(o rosetta.Outcome, at time.Time) []Payload {
	var out []Payload
	for _, r := range o.Rejections {
		if p, ok := FromCode(r.Code, at); ok {
			p.DefinitionID, p.Cluster, p.Detail = r.DefinitionID, r.Cluster, r.Detail
			out = append(out, p)
		}
	}
	for _, d := range o.Diagnostics {
		if p, ok := FromCode(d.Code, at); ok {
			p.DefinitionID, p.Cluster, p.Detail = d.DefinitionID, d.Cluster, d.Detail
			out = append(out, p)
		}
	}
	return out
}
