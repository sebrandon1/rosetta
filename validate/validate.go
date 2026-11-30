// Package validate checks a mapping's query result against the catalog's
// resultHandling rules and turns each sample into an identified series.
package validate

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/thanos"
)

// ForwardingLabels are added by ACM forwarding and Thanos. They are never
// identity or dimensions. pod, namespace, container, job and service are
// deliberately not here: for many metrics they're real dimensions.
var ForwardingLabels = []string{"__name__", "receive", "tenant_id", "prometheus", "clusterID", "clusterType"}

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
)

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

// Normalize validates samples for mapping m with measurement unit unit.
func Normalize(m *catalog.Mapping, unit string, samples []thanos.Sample) ([]Series, []Diagnostic, error) {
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
		ser := Series{Identity: id, Dimensions: dimensions(m, s.Labels), Value: s.Value, Timestamp: s.Timestamp}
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
			g = slices.SortedFunc(slices.Values(g), func(a, b Series) int { return b.Timestamp.Compare(a.Timestamp) })
		}
		out = append(out, g[0])
	}

	diags = append(diags, checkRange(unit, out)...)
	return out, diags, nil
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
	maxV := math.Inf(-1)
	for i := range series {
		v := series[i].Value
		maxV = max(maxV, v)
		if v < b.lo || v > b.hi {
			series[i].Suspect = true
			diags = append(diags, Diagnostic{DiagOutOfRange, fmt.Sprintf("%g outside %s range for %s", v, unit, labelString(series[i].Identity))})
		}
	}
	if unit == "percent" && maxV > 0 && maxV <= 1 {
		diags = append(diags, Diagnostic{DiagPercentAsRatio, fmt.Sprintf("all values <= 1 (max %g) for a percent unit", maxV)})
	}
	return diags
}

func identity(m *catalog.Mapping, labels map[string]string) (map[string]string, []string) {
	id := make(map[string]string, len(m.IdentityLabels))
	var missing []string
	for _, l := range m.IdentityLabels {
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
			if slices.Contains(m.IdentityLabels, k) || slices.Contains(ForwardingLabels, k) ||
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
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%q", k, l[k])
	}
	return "{" + strings.Join(parts, ",") + "}"
}
