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

// nodeIdentityLabels are the identity labels that name a node within a cluster.
var nodeIdentityLabels = []string{"instance", "node"}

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
	label := ""
	for _, l := range nodeIdentityLabels {
		if slices.Contains(m.IdentityLabels, l) {
			label = l
			break
		}
	}
	if label == "" {
		return parts[0], nil
	}
	nodes := slices.Clone(c.Nodes)
	slices.Sort(nodes)
	nodes = slices.Compact(nodes)
	if len(nodes) == 1 {
		parts = append(parts, fmt.Sprintf("%s=%s", label, Quote(nodes[0])))
	} else {
		alts := make([]string, len(nodes))
		for i, n := range nodes {
			if n == "" {
				return "", fmt.Errorf("%w: blank node name", ErrEmptyScope)
			}
			alts[i] = regexp.QuoteMeta(n)
		}
		parts = append(parts, fmt.Sprintf("%s=~%s", label, Quote(strings.Join(alts, "|"))))
	}
	return strings.Join(parts, ","), nil
}

// Quote returns s as a double-quoted PromQL string literal.
func Quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
