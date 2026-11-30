// Package spoof generates plausible, deterministic Thanos responses for every
// mapping in a catalog, plus a resolver that accepts any identity. Tests use it
// to drive the whole catalog through the engine, and demos use it to run
// without a lab.
package spoof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

// Timestamp is the sample time used for every spoofed series (Unix seconds).
const Timestamp = 1796072497.43

// spoofedDimensionLabels are given to mappings that keep all remaining labels
// as dimensions, so each spoofed resource gets two distinct series.
var spoofedDimensionLabels = []string{"namespace", "pod"}

// forwardingLabels mimic what ACM adds to every forwarded series.
var forwardingLabels = map[string]string{
	"receive":   "true",
	"clusterID": "00000000-0000-4000-8000-000000000001",
}

// Fixture renders every mapping in c for cluster and returns a fixture with
// one spoofed response per rendered query. Mappings that don't render (for
// example, disabled or unsupported ones) are skipped, so the engine reports
// them the same way it would against a real Thanos.
func Fixture(c *catalog.Catalog, cluster scope.Cluster, nodes []string, opts render.Options) (thanos.Fixture, error) {
	if len(nodes) == 0 {
		return nil, errors.New("spoof: at least one node is required")
	}
	fx := thanos.Fixture{}
	for _, m := range c.Mappings {
		q, err := render.Render(m, cluster, opts)
		if err != nil {
			continue
		}
		body, err := json.Marshal(response(m, c.Unit(m), cluster.Name, nodes))
		if err != nil {
			return nil, err
		}
		fx[q] = body
	}
	return fx, nil
}

type sample struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

func response(m *catalog.Mapping, unit, cluster string, nodes []string) map[string]any {
	var series []sample
	for i, labels := range identities(m, cluster, nodes) {
		if len(m.SumBy) > 0 {
			// An aggregated query returns only the sum-by labels.
			series = append(series, sample{Metric: labels, Value: [2]any{Timestamp, value(m.Name, unit, i)}})
			continue
		}
		for j, dims := range dimensionSets(m, i) {
			metric := map[string]string{"__name__": metricName(m)}
			for k, v := range forwardingLabels {
				metric[k] = v
			}
			for k, v := range m.FixedMatchers {
				metric[k] = v
			}
			for k, v := range labels {
				metric[k] = v
			}
			for k, v := range dims {
				metric[k] = v
			}
			series = append(series, sample{Metric: metric, Value: [2]any{Timestamp, value(m.Name, unit, i*10+j)}})
		}
	}
	return map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": series}}
}

// identities returns one identity label set per spoofed resource.
func identities(m *catalog.Mapping, cluster string, nodes []string) []map[string]string {
	nodeLabel := ""
	for _, l := range m.IdentityLabels {
		if l == "instance" || l == "node" {
			nodeLabel = l
		}
	}
	if nodeLabel == "" {
		return []map[string]string{{"cluster": cluster}}
	}
	out := make([]map[string]string, len(nodes))
	for i, n := range nodes {
		out[i] = map[string]string{"cluster": cluster, nodeLabel: n}
	}
	return out
}

// dimensionSets returns the dimension labels for each series of one resource.
func dimensionSets(m *catalog.Mapping, resource int) []map[string]string {
	labels := m.DimensionLabels
	if m.DimensionPolicy != nil && m.DimensionPolicy.Mode == catalog.DimensionModePreserveAll && len(labels) == 0 {
		labels = spoofedDimensionLabels
	}
	if len(labels) == 0 {
		return []map[string]string{nil}
	}
	sets := make([]map[string]string, 2)
	for j := range sets {
		sets[j] = map[string]string{}
		for _, l := range labels {
			sets[j][l] = fmt.Sprintf("%s-%d-%d", l, resource, j)
		}
	}
	return sets
}

func metricName(m *catalog.Mapping) string {
	if len(m.SourceMetrics) > 0 {
		return m.SourceMetrics[0]
	}
	return m.Name
}

// value returns a deterministic value that fits unit.
func value(name, unit string, i int) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name + "/" + strconv.Itoa(i)))
	f := float64(h.Sum32()%10000) / 10000 // [0, 1)
	var v float64
	switch unit {
	case "ratio":
		v = f
	case "percent":
		v = 1 + f*99 // keep above 1 so it doesn't look like a ratio
	case "boolean":
		v = float64(int(f * 2))
	case "celsius":
		v = 30 + f*40
	case "bytes":
		v = float64(int64(1<<30 + f*float64(int64(1)<<36)))
	case "cores":
		v = float64(int(1 + f*64))
	case "count", "status", "":
		v = float64(int(f * 100))
	default: // rates, durations
		v = f * 1000
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// Resolver accepts every identity and derives a stable resource ID from it.
type Resolver struct{}

// Resolve implements project.Resolver.
func (Resolver) Resolve(_ context.Context, class string, id map[string]string) (project.Resource, bool, error) {
	parts := []string{strings.ToLower(class), id["cluster"]}
	for _, l := range []string{"instance", "node"} {
		if v, ok := id[l]; ok {
			parts = append(parts, v)
		}
	}
	return project.Resource{ID: strings.Join(parts, "/"), TypeID: "type-" + strings.ToLower(class)}, true, nil
}
