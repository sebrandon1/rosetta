// Command presence runs rosetta's catalog presence check against a live
// Thanos or Prometheus query API and prints a summary.
//
// Usage:
//
//	THANOS_URL=http://localhost:9090 go run ./hack/presence -clusters spoke-1,spoke-2
//
// THANOS_TOKEN, when set, is sent as a bearer token. -json prints the full
// report instead of the summary.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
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
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "presence:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("presence", flag.ContinueOnError)
	url := fs.String("url", os.Getenv("THANOS_URL"), "query API root (default $THANOS_URL)")
	clusterList := fs.String("clusters", os.Getenv("CLUSTERS"), "comma-separated cluster names (default $CLUSTERS)")
	lookback := fs.Duration("lookback", 0, "presence window (default 3 x forward interval)")
	interval := fs.Duration("forward-interval", 0, "ACM forwarding interval (default 5m)")
	insecure := fs.Bool("insecure", false, "skip TLS verification (port-forward only)")
	concurrency := fs.Int("concurrency", 8, "queries in flight")
	timeout := fs.Duration("timeout", 30*time.Second, "per-query timeout")
	asJSON := fs.Bool("json", false, "print the full report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *url == "" || *clusterList == "" {
		return fmt.Errorf("set -url (or THANOS_URL) and -clusters (or CLUSTERS)")
	}
	var clusters []scope.Cluster
	for c := range strings.SplitSeq(*clusterList, ",") {
		clusters = append(clusters, scope.Cluster{Name: strings.TrimSpace(c)})
	}

	opts := httpx.Options{Timeout: *timeout}
	if *insecure {
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in, for local port-forwards
	}
	cat, err := rosetta.NewDefaultCatalog()
	if err != nil {
		return err
	}
	eng := &rosetta.Engine{
		Catalog:     cat,
		Querier:     thanos.NewClient(*url, os.Getenv("THANOS_TOKEN"), opts),
		Render:      render.Options{ForwardInterval: *interval, SourceBindings: render.LegacyCollectorBindings()},
		Concurrency: *concurrency,
	}
	report, err := eng.CheckPresence(context.Background(), clusters, time.Now(), *lookback)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	return summarize(out, report)
}

// summarize prints counts by status and reason, then each absent or failed
// measure with what is missing.
func summarize(out io.Writer, r rosetta.PresenceReport) error {
	type row struct {
		status rosetta.PresenceStatus
		reason rosetta.Code
	}
	counts := map[row]int{}
	for _, m := range r.Measures {
		counts[row{m.Status, m.Reason}]++
	}
	rows := slices.SortedFunc(maps.Keys(counts), func(a, b row) int {
		return cmp.Or(cmp.Compare(a.status, b.status), cmp.Compare(a.reason, b.reason))
	})

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	// tabwriter buffers until Flush, which reports any write error.
	line := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	line("Lookback: %s, measures: %d\n\nSTATUS\tREASON\tCOUNT\n", render.Duration(r.Lookback), len(r.Measures))
	for _, k := range rows {
		line("%s\t%s\t%d\n", k.status, cmp.Or(string(k.reason), "-"), counts[k])
	}
	line("\nCLASS\tMEASURE\tSTATUS\tMISSING ON SOME CLUSTER / ERROR\n")
	for _, m := range r.Measures {
		switch {
		case m.Status == rosetta.PresenceQueryFailed:
			line("%s\t%s\t%s\t%s\n", m.Class, m.Name, m.Status, m.Detail)
		case len(m.MissingSources) > 0:
			line("%s\t%s\t%s\t%s\n", m.Class, m.Name, m.Status, strings.Join(m.MissingSources, ", "))
		}
	}
	return w.Flush()
}
