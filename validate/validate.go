// Package validate checks a mapping's query result against the catalog's
// resultHandling rules and turns each sample into an identified series.
package validate

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/thanos"
)

// ClusterIDLabel is ACM's forwarding label holding the managed cluster ID.
const ClusterIDLabel = "clusterID"

// ForwardingLabels are added by ACM forwarding and Thanos. They are never
// identity or dimensions. pod, namespace, container, job and service are
// deliberately not here: for many metrics they're real dimensions.
var ForwardingLabels = []string{"__name__", "receive", "tenant_id", "prometheus", ClusterIDLabel, "clusterType"}

// ErrAmbiguousSeries means two series share identity and dimensions but
// disagree on value. Per resultHandling.multipleSeriesPerIdentityAndDimensions,
// the mapping is rejected until a filter or aggregation resolves it.
var ErrAmbiguousSeries = errors.New("multiple series per identity and dimensions")

// Series is one validated observation.
type Series struct {
	Identity   map[string]string
	Dimensions map[string]string
	Value      float64
	Timestamp  time.Time
	// Suspect is set when the value is outside the plausible range for its unit.
	Suspect bool
	// ClusterID is the series' ACM "clusterID" forwarding label, or "" when no
	// copy of the series carried one. It is never part of the identity or a
	// dimension; resolvers may use it only to cross-check the cluster name.
	ClusterID string
	// ReportedUnit is the unit the value is known to be in: the conversion
	// target, or the source unit when a percent series turns out to hold
	// ratios. It is empty when the unit was not asserted.
	ReportedUnit string
	// SourceSampleTime is when the source last sampled this series, when the
	// caller recovered it with a range read. Timestamp stays the collection
	// time reported to the SMO.
	SourceSampleTime *time.Time
}

// Diagnostic records a series that was dropped or adjusted, or a warning.
type Diagnostic struct {
	Code    string
	Message string
}

// Diagnostic codes.
const (
	DiagNonFinite      = "NON_FINITE_VALUE"
	DiagMissingID      = "MISSING_IDENTITY_LABEL"
	DiagDeduplicated   = "DEDUPLICATED_EQUIVALENT_SERIES"
	DiagOutOfRange     = "VALUE_OUT_OF_UNIT_RANGE"
	DiagPercentAsRatio = "PERCENT_LOOKS_LIKE_RATIO"
	DiagUnitConverted  = "UNIT_CONVERTED"
)

// Convention says how percent and ratio values are reported.
type Convention string

const (
	// ConventionKeep reports values as the source supplies them.
	ConventionKeep Convention = ""
	// ConventionPercentToRatio divides percent values by 100.
	ConventionPercentToRatio Convention = "percent-to-ratio"
	// ConventionRatioToPercent multiplies ratio values by 100.
	ConventionRatioToPercent Convention = "ratio-to-percent"
)

// DefaultSampleSkewTolerance is how far apart two inputs' latest samples may
// be before a multi-input mapping is flagged.
const DefaultSampleSkewTolerance = 5 * time.Minute

// Options controls normalization.
type Options struct {
	// Convention converts percent or ratio values to one convention. The zero
	// value keeps the source unit.
	Convention Convention
	// SampleSkewTolerance is how far apart the latest samples of a multi-input
	// mapping's sources may be. Zero means DefaultSampleSkewTolerance.
	SampleSkewTolerance time.Duration
}

// SkewTolerance returns SampleSkewTolerance, or the default when unset.
func (o Options) SkewTolerance() time.Duration {
	if o.SampleSkewTolerance <= 0 {
		return DefaultSampleSkewTolerance
	}
	return o.SampleSkewTolerance
}

type bounds struct{ lo, hi float64 }

var unitRanges = map[string]bounds{
	"ratio":   {0, 1.0001},
	"percent": {0, 100.0001},
	"boolean": {0, 1},
	"celsius": {-20, 130},
}

var nonNegativeUnits = []string{
	"bytes", "cores", "count", "seconds", "bytes/s", "packets/s", "faults/s",
	"requests/s", "segments/s", "seconds/s", "microseconds", "milliseconds",
}

// Normalize validates samples for mapping m with measurement unit unit. It is
// NormalizeWith with the default options.
func Normalize(m *catalog.Mapping, unit string, samples []thanos.Sample) ([]Series, []Diagnostic, error) {
	return NormalizeWith(m, unit, samples, Options{})
}

// NormalizeWith validates samples for mapping m with measurement unit unit,
// applying the unit convention in opts.
func NormalizeWith(m *catalog.Mapping, unit string, samples []thanos.Sample, opts Options) ([]Series, []Diagnostic, error) {
	var diags []Diagnostic
	groups := map[string][]Series{}
	var order []string
	for _, s := range samples {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
			diags = append(diags, Diagnostic{DiagNonFinite, labelString(s.Labels)})
			continue
		}
		id, missing := identity(m, s.Labels)
		if len(missing) > 0 {
			diags = append(diags, Diagnostic{DiagMissingID, fmt.Sprintf("missing %s on %s", strings.Join(missing, ","), labelString(s.Labels))})
			continue
		}
		ser := Series{Identity: id, Dimensions: dimensions(m, s.Labels), Value: s.Value, Timestamp: s.Timestamp, ClusterID: s.Labels[ClusterIDLabel]}
		k := labelString(id) + labelString(ser.Dimensions)
		if _, seen := groups[k]; !seen {
			order = append(order, k)
		}
		groups[k] = append(groups[k], ser)
	}

	out := make([]Series, 0, len(order))
	for _, k := range order {
		g := groups[k]
		if len(g) > 1 {
			for _, s := range g[1:] {
				if s.Value != g[0].Value {
					return nil, diags, fmt.Errorf("%w: %d series for %s", ErrAmbiguousSeries, len(g), k)
				}
			}
			diags = append(diags, Diagnostic{DiagDeduplicated, fmt.Sprintf("%d equal series for %s", len(g), k)})
		}
		latest := slices.MaxFunc(g, func(a, b Series) int { return a.Timestamp.Compare(b.Timestamp) })
		if latest.ClusterID == "" {
			// A copy forwarded without the label must not hide one that has it.
			if i := slices.IndexFunc(g, func(s Series) bool { return s.ClusterID != "" }); i >= 0 {
				latest.ClusterID = g[i].ClusterID
			}
		}
		out = append(out, latest)
	}

	out, unit, convDiags := applyConvention(unit, out, opts.Convention)
	diags = append(diags, convDiags...)
	diags = append(diags, checkRange(unit, out)...)
	return out, diags, nil
}

// applyConvention rewrites percent or ratio values into the requested
// convention and returns the unit they are now expressed in.
func applyConvention(unit string, series []Series, conv Convention) ([]Series, string, []Diagnostic) {
	if len(series) == 0 || conv == ConventionKeep {
		return series, unit, nil
	}
	switch {
	case conv == ConventionPercentToRatio && unit == "percent":
		// A percent series whose values are all at most 1 is already a ratio;
		// dividing it again would be wrong.
		if maxV := maxValue(series); maxV <= 1 {
			// The series is already a ratio. Dividing it again would be
			// wrong, so report it as what it is.
			for i := range series {
				series[i].ReportedUnit = "ratio"
			}
			return series, "ratio", []Diagnostic{{DiagPercentAsRatio, fmt.Sprintf("all values <= 1 (max %g); reported as ratio", maxV)}}
		}
		for i := range series {
			series[i].Value /= 100
			series[i].ReportedUnit = "ratio"
		}
		return series, "ratio", []Diagnostic{{DiagUnitConverted, "percent converted to ratio"}}
	case conv == ConventionRatioToPercent && unit == "ratio":
		for i := range series {
			series[i].Value *= 100
			series[i].ReportedUnit = "percent"
		}
		return series, "percent", []Diagnostic{{DiagUnitConverted, "ratio converted to percent"}}
	}
	return series, unit, nil
}

func checkRange(unit string, series []Series) []Diagnostic {
	b, ok := unitRanges[unit]
	if !ok && slices.Contains(nonNegativeUnits, unit) {
		b, ok = bounds{0, math.Inf(1)}, true
	}
	if !ok || len(series) == 0 {
		return nil
	}
	var diags []Diagnostic
	maxV := maxValue(series)
	for i := range series {
		if v := series[i].Value; v < b.lo || v > b.hi {
			series[i].Suspect = true
			diags = append(diags, Diagnostic{DiagOutOfRange, fmt.Sprintf("%g outside %s range for %s", v, unit, labelString(series[i].Identity))})
		}
	}
	if unit == "percent" && maxV > 0 && maxV <= 1 {
		diags = append(diags, Diagnostic{DiagPercentAsRatio, fmt.Sprintf("all values <= 1 (max %g) for a percent unit", maxV)})
	}
	return diags
}

// maxValue returns the largest value in series, or -Inf when it is empty.
func maxValue(series []Series) float64 {
	maxV := math.Inf(-1)
	for _, s := range series {
		maxV = max(maxV, s.Value)
	}
	return maxV
}

func identity(m *catalog.Mapping, labels map[string]string) (map[string]string, []string) {
	required := m.IdentityLabels
	// Hardware series identify a server by node_name, but physical-server
	// measures derived from node-exporter already carry a node label.
	if m.Class == catalog.ClassPhysicalServer && m.NodeLabel() == "" &&
		!slices.Contains(required, catalog.PhysicalServerIdentityLabel) {
		required = append(slices.Clone(required), catalog.PhysicalServerIdentityLabel)
	}
	id := make(map[string]string, len(required))
	var missing []string
	for _, l := range required {
		v, ok := labels[l]
		if !ok || v == "" {
			missing = append(missing, l)
			continue
		}
		id[l] = v
	}
	return id, missing
}

// dimensions applies the mapping's dimension policy. Under
// PRESERVE_ALL_REMAINING_LABELS every label that isn't identity, forwarding,
// excluded or a fixed matcher is a dimension; otherwise only the declared
// dimension labels are.
func dimensions(m *catalog.Mapping, labels map[string]string) map[string]string {
	dims := map[string]string{}
	if m.DimensionPolicy != nil && m.DimensionPolicy.Mode == catalog.DimensionModePreserveAll {
		for k, v := range labels {
			if slices.Contains(m.IdentityLabels, k) || k == catalog.PhysicalServerIdentityLabel ||
				slices.Contains(ForwardingLabels, k) ||
				slices.Contains(m.DimensionPolicy.ExcludeLabels, k) {
				continue
			}
			if _, fixed := m.FixedMatchers[k]; fixed {
				continue
			}
			dims[k] = v
		}
		return dims
	}
	for _, l := range m.DimensionLabels {
		if v, ok := labels[l]; ok {
			dims[l] = v
		}
	}
	return dims
}

func labelString(l map[string]string) string {
	keys := slices.Sorted(maps.Keys(l))
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%q", k, l[k])
	}
	return "{" + strings.Join(parts, ",") + "}"
}
