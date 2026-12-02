// Command resolve evaluates the Tier-0 measures against a live Thanos with
// the O2IMS inventory resolver and prints how the series resolved.
//
// Usage:
//
//	THANOS_URL=http://localhost:9090 O2IMS_URL=https://o2ims.apps.<hub> O2IMS_TOKEN=$(oc create token ...) \
//	  go run ./hack/resolve [-clusters a,b] [-physical] [-insecure]
//
// O2IMS_INVENTORY_URL, when set, serves the inventory API (for example a
// second port-forward). -clusters defaults to every NodeCluster in the
// inventory.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/inventory"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "resolve:", err)
		os.Exit(1)
	}
}

type config struct {
	thanosURL, o2imsURL, inventoryURL, token, clusters string
	insecure, physical                                 bool
	timeout                                            time.Duration
}

func parse(args []string) (config, error) {
	var c config
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	fs.StringVar(&c.thanosURL, "thanos-url", os.Getenv("THANOS_URL"), "Thanos query API root (default $THANOS_URL)")
	fs.StringVar(&c.o2imsURL, "o2ims-url", os.Getenv("O2IMS_URL"), "O2IMS API root (default $O2IMS_URL)")
	fs.StringVar(&c.inventoryURL, "o2ims-inventory-url", os.Getenv("O2IMS_INVENTORY_URL"), "O2IMS inventory API root, when separate (default $O2IMS_INVENTORY_URL)")
	fs.StringVar(&c.clusters, "clusters", os.Getenv("CLUSTERS"), "comma-separated cluster names (default: every NodeCluster)")
	fs.BoolVar(&c.insecure, "insecure", false, "skip TLS verification (port-forward only)")
	fs.BoolVar(&c.physical, "physical", false, "also evaluate the PhysicalServer measures with Tier-0 names")
	fs.DurationVar(&c.timeout, "timeout", 30*time.Second, "per-request timeout")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c.token = os.Getenv("O2IMS_TOKEN")
	if c.thanosURL == "" || c.o2imsURL == "" {
		return c, fmt.Errorf("set -thanos-url (or THANOS_URL) and -o2ims-url (or O2IMS_URL)")
	}
	return c, nil
}

func run(ctx context.Context, args []string, out io.Writer) error {
	c, err := parse(args)
	if err != nil {
		return err
	}
	opts := httpx.Options{Timeout: c.timeout}
	if c.insecure {
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in, for local port-forwards
	}
	client := inventory.NewClient(c.o2imsURL, c.token, opts)
	client.InventoryBaseURL = c.inventoryURL

	ncs, err := client.NodeClusters(ctx)
	if err != nil {
		return err
	}
	clusters := clusterScope(c.clusters, ncs)
	if len(clusters) == 0 {
		return fmt.Errorf("no clusters: the inventory has no NodeClusters and -clusters is empty")
	}

	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		return err
	}
	ids, err := measureIDs(cat, c.physical)
	if err != nil {
		return err
	}
	resolver := &inventory.Resolver{Lister: client}
	eng := &rosetta.Engine{
		Catalog:     cat,
		Querier:     thanos.NewClient(c.thanosURL, "", httpx.Options{Timeout: c.timeout}),
		Resolver:    resolver,
		Render:      render.Options{SourceBindings: render.LegacyCollectorBindings()},
		Concurrency: 8,
	}
	res, err := eng.Evaluate(ctx, rosetta.Request{JobID: "resolver-lab", DefinitionIDs: ids, Clusters: clusters, At: time.Now()})
	if err != nil {
		return err
	}
	return summarize(out, cat, ncs, res, resolver.Stats())
}

// clusterScope returns the requested clusters, or every NodeCluster name.
func clusterScope(list string, ncs []inventory.NodeCluster) []scope.Cluster {
	var names []string
	if list != "" {
		for n := range strings.SplitSeq(list, ",") {
			names = append(names, strings.TrimSpace(n))
		}
	} else {
		for _, nc := range ncs {
			names = append(names, nc.Name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	out := make([]scope.Cluster, len(names))
	for i, n := range names {
		out[i] = scope.Cluster{Name: n}
	}
	return out
}

// measureIDs returns the Tier-0 definition IDs, plus the PhysicalServer
// measures with the same names when physical is set.
func measureIDs(cat *catalog.Catalog, physical bool) ([]string, error) {
	tier0, err := cat.Tier0()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range tier0 {
		ids = append(ids, m.DefinitionID)
	}
	if physical {
		for _, name := range catalog.Tier0Names {
			if m, ok := cat.ByName(catalog.ClassPhysicalServer, name); ok {
				ids = append(ids, m.DefinitionID)
			}
		}
	}
	return ids, nil
}

// classCounts tallies one class's outcome.
type classCounts struct {
	records, unresolved int
	rejections          map[rosetta.Code]int
}

func summarize(out io.Writer, cat *catalog.Catalog, ncs []inventory.NodeCluster, res rosetta.Result, stats inventory.Stats) error {
	classOf := func(id string) string {
		if m, ok := cat.ByID(id); ok {
			return m.Class
		}
		return "?"
	}
	byClass := map[string]*classCounts{}
	get := func(class string) *classCounts {
		if byClass[class] == nil {
			byClass[class] = &classCounts{rejections: map[rosetta.Code]int{}}
		}
		return byClass[class]
	}
	for _, r := range res.Records {
		get(classOf(r.PerformanceMeasurementDefinitionID)).records++
	}
	var unresolved []string
	perCluster := map[string]int{} // "class cluster" -> unresolved series
	for _, d := range res.Diagnostics {
		if d.Code == rosetta.CodeUnresolvedIdentity {
			get(classOf(d.DefinitionID)).unresolved++
			perCluster[classOf(d.DefinitionID)+"\t"+d.Cluster]++
			unresolved = append(unresolved, fmt.Sprintf("%s\t%s\t%s", classOf(d.DefinitionID), d.Name, d.Detail))
		}
	}
	var failures []string
	for _, r := range res.Rejections {
		get(classOf(r.DefinitionID)).rejections[r.Code]++
		if r.Code == rosetta.CodeResolverFailed {
			failures = append(failures, fmt.Sprintf("%s\t%s\t%s", r.Cluster, r.Name, r.Detail))
		}
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	// tabwriter buffers until Flush, which reports any write error.
	line := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

	line("CLASS\tRECORDS\tUNRESOLVED SERIES\tREJECTIONS\n")
	for _, class := range slices.Sorted(maps.Keys(byClass)) {
		cc := byClass[class]
		var rej []string
		for _, code := range slices.Sorted(maps.Keys(cc.rejections)) {
			rej = append(rej, fmt.Sprintf("%s=%d", code, cc.rejections[code]))
		}
		line("%s\t%d\t%d\t%s\n", class, cc.records, cc.unresolved, cmp.Or(strings.Join(rej, " "), "-"))
	}

	names := map[string]int{}
	for _, nc := range ncs {
		names[nc.Name]++
	}
	var dups []string
	for _, n := range slices.Sorted(maps.Keys(names)) {
		if names[n] > 1 {
			dups = append(dups, fmt.Sprintf("%s (%d)", n, names[n]))
		}
	}
	line("\nNodeClusters: %d; duplicated names: %s\n", len(ncs), cmp.Or(strings.Join(dups, ", "), "none"))
	line("clusterID cross-check: %d checked, %d mismatched\n", stats.ClusterIDChecked, stats.ClusterIDMismatched)

	line("\nUNRESOLVED SERIES BY CLASS AND CLUSTER\n")
	for _, k := range slices.Sorted(maps.Keys(perCluster)) {
		line("%s\t%d\n", k, perCluster[k])
	}

	slices.Sort(unresolved)
	unresolved = slices.Compact(unresolved)
	line("\nUNRESOLVED (%d distinct)\n", len(unresolved))
	for _, u := range unresolved {
		line("%s\n", u)
	}
	if len(failures) > 0 {
		line("\nRESOLVER_FAILED\n")
		for _, f := range failures {
			line("%s\n", f)
		}
	}
	return w.Flush()
}
