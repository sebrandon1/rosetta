// Package scope turns an inventory-derived resource scope into PromQL label
// matchers. Every query is bounded to exactly one cluster, as the catalog's
// sourceBindingPolicy requires; an empty scope is an error, never an
// unbounded query.
package scope

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sebrandon1/rosetta/catalog"
)

// ErrEmptyScope means the scope resolved to nothing, so no query may be issued.
var ErrEmptyScope = errors.New("empty resolved scope")

// Cluster is the scope for one collecting cluster. Nodes optionally narrows
// node-level mappings to specific nodes; it's ignored for cluster-level ones.
type Cluster struct {
	Name  string
	Nodes []string
}

// Matchers renders the label matchers for m, without surrounding braces.
func (c Cluster) Matchers(m *catalog.Mapping) (string, error) {
	if c.Name == "" {
		return "", ErrEmptyScope
	}
	parts := []string{fmt.Sprintf("cluster=%s", Quote(c.Name))}
	if len(c.Nodes) == 0 {
		return parts[0], nil
	}
	label := m.NodeLabel()
	if label == "" {
		return parts[0], nil
	}
	nodes := slices.Clone(c.Nodes)
	slices.Sort(nodes)
	nodes = slices.Compact(nodes)
	if len(nodes) > 1 && slices.Contains(nodes, "") {
		return "", fmt.Errorf("%w: blank node name", ErrEmptyScope)
	}
	parts = append(parts, MatchAny(label, nodes))
	return strings.Join(parts, ","), nil
}

// MatchAny returns a matcher for label equal to any of values: an exact
// match for one value, an anchored regex alternation of the escaped values
// otherwise. values must not be empty.
func MatchAny(label string, values []string) string {
	if len(values) == 1 {
		return fmt.Sprintf("%s=%s", label, Quote(values[0]))
	}
	alts := make([]string, len(values))
	for i, v := range values {
		alts[i] = regexp.QuoteMeta(v)
	}
	return fmt.Sprintf("%s=~%s", label, Quote(strings.Join(alts, "|")))
}

// Quote returns s as a double-quoted PromQL string literal.
func Quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
