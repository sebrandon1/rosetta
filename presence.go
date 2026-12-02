package rosetta

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
)

// PresenceStatus is the presence of one catalog measure on the checked clusters.
type PresenceStatus string

// Presence statuses.
const (
	// PresencePresent means every source metric has a series on at least one cluster.
	PresencePresent PresenceStatus = "PRESENT"
	// PresenceAbsent means no cluster has a series for every source metric.
	PresenceAbsent PresenceStatus = "ABSENT"
	// PresenceNotRunnable means Render refuses the mapping, so it was not queried.
	PresenceNotRunnable PresenceStatus = "NOT_RUNNABLE"
	// PresenceQueryFailed means a query for one of the source metrics failed.
	PresenceQueryFailed PresenceStatus = "QUERY_FAILED"
)

// presenceBatchSize is how many clusters one presence query covers.
const presenceBatchSize = 50

// PresenceReport is the result of CheckPresence, one entry per catalog
// mapping in catalog order.
type PresenceReport struct {
	Lookback time.Duration
	Measures []MeasurePresence
}

// MeasurePresence is the presence of one catalog measure.
type MeasurePresence struct {
	DefinitionID string
	Name         string
	Class        string
	Status       PresenceStatus
	// Reason is the rejection code when NOT_RUNNABLE.
	Reason Code `json:",omitempty"`
	// Detail is the render refusal or query error, when there is one.
	Detail string `json:",omitempty"`
	// Clusters says, per checked cluster, whether every source metric has a
	// series there. Set when PRESENT or ABSENT.
	Clusters map[string]bool `json:",omitempty"`
	// MissingSources lists the source metrics that have no series on at least
	// one checked cluster, sorted. Set when PRESENT or ABSENT.
	MissingSources []string `json:",omitempty"`
}

// Counts returns how many measures have each status.
func (r PresenceReport) Counts() map[PresenceStatus]int {
	out := map[PresenceStatus]int{}
	for _, m := range r.Measures {
		out[m.Status]++
	}
	return out
}

// DefaultPresenceLookback returns the default lookback for CheckPresence:
// three forwarding intervals, so one or two missed forwards do not make a
// source look absent.
func DefaultPresenceLookback(opts render.Options) time.Duration {
	return 3 * opts.Interval()
}

// presenceJob is one presence query: one source selector over one batch of
// clusters.
type presenceJob struct {
	selector string // the source metric with its source-binding matchers
	batch    int
}

// presenceAnswer is the outcome of one presence job: the clusters that have
// at least one series.
type presenceAnswer struct {
	clusters map[string]bool
	err      error
}

// CheckPresence reports, for every catalog mapping, whether its source
// metrics have series on each cluster within lookback before at. It queries
// source metrics, not rendered expressions, so an absent measure names the
// input that is missing. Each distinct source selector is queried once per
// batch of clusters, whatever the number of mappings that use it.
//
// Mappings that Render refuses are reported as NOT_RUNNABLE with the refusal
// code and are not queried. A lookback of zero or less means
// DefaultPresenceLookback. Only Catalog and Querier are required; the
// Resolver is not used. Engine.Concurrency bounds the queries in flight.
//
// A source metric is checked by name and source-binding matchers only: a
// mapping whose PromQL filters further (fixed matchers, label selectors) can
// still be PRESENT and then produce no records.
func (e *Engine) CheckPresence(ctx context.Context, clusters []scope.Cluster, at time.Time, lookback time.Duration) (PresenceReport, error) {
	switch {
	case e.Catalog == nil:
		return PresenceReport{}, fmt.Errorf("rosetta: %w: Catalog", ErrIncompleteEngine)
	case e.Querier == nil:
		return PresenceReport{}, fmt.Errorf("rosetta: %w: Querier", ErrIncompleteEngine)
	}
	names, err := clusterNames(clusters)
	if err != nil {
		return PresenceReport{}, err
	}
	if lookback <= 0 {
		lookback = DefaultPresenceLookback(e.Render)
	}
	batches := slices.Collect(slices.Chunk(names, presenceBatchSize))

	report := PresenceReport{Lookback: lookback, Measures: make([]MeasurePresence, len(e.Catalog.Mappings))}
	// selectors[i] holds the source selectors of mapping i, nil when it is not queried.
	selectors := make([][]string, len(e.Catalog.Mappings))
	jobIndex := map[presenceJob]int{}
	var jobs []presenceJob
	for i, m := range e.Catalog.Mappings {
		mp := MeasurePresence{DefinitionID: m.DefinitionID, Name: m.Name, Class: m.Class}
		sels, code, detail := e.sourceSelectors(m, clusters[0])
		if code != "" {
			mp.Status, mp.Reason, mp.Detail = PresenceNotRunnable, code, detail
			report.Measures[i] = mp
			continue
		}
		report.Measures[i] = mp
		selectors[i] = sels
		for _, sel := range sels {
			for b := range batches {
				j := presenceJob{sel, b}
				if _, ok := jobIndex[j]; !ok {
					jobIndex[j] = len(jobs)
					jobs = append(jobs, j)
				}
			}
		}
	}

	answers, err := e.runPresenceJobs(ctx, jobs, batches, at, lookback)
	if err != nil {
		return PresenceReport{}, err
	}

	for i, sels := range selectors {
		if sels == nil {
			continue
		}
		mp := &report.Measures[i]
		present := map[string]map[string]bool{} // selector -> clusters
		for _, sel := range sels {
			present[sel] = map[string]bool{}
			for b := range batches {
				a := answers[jobIndex[presenceJob{sel, b}]]
				if a.err != nil && mp.Status != PresenceQueryFailed {
					mp.Status, mp.Detail = PresenceQueryFailed, a.err.Error()
				}
				for c := range a.clusters {
					present[sel][c] = true
				}
			}
		}
		if mp.Status == PresenceQueryFailed {
			continue
		}
		fillPresence(mp, e.Catalog.Mappings[i].SourceMetrics, sels, present, names)
	}
	return report, nil
}

// fillPresence sets Clusters, MissingSources and Status from the per-selector
// cluster sets. metrics and sels are parallel.
func fillPresence(mp *MeasurePresence, metrics, sels []string, present map[string]map[string]bool, clusters []string) {
	mp.Clusters = make(map[string]bool, len(clusters))
	missing := map[string]bool{}
	mp.Status = PresenceAbsent
	for _, c := range clusters {
		all := true
		for k, sel := range sels {
			if !present[sel][c] {
				all = false
				missing[metrics[k]] = true
			}
		}
		mp.Clusters[c] = all
		if all {
			mp.Status = PresencePresent
		}
	}
	for m := range missing {
		mp.MissingSources = append(mp.MissingSources, m)
	}
	slices.Sort(mp.MissingSources)
}

// sourceSelectors returns the presence selector of each source metric of m,
// in SourceMetrics order, or the code and detail of why m is not runnable.
func (e *Engine) sourceSelectors(m *catalog.Mapping, c scope.Cluster) ([]string, Code, string) {
	if _, err := render.Render(m, c, e.Render); err != nil {
		return nil, renderCode(err), err.Error()
	}
	if len(m.SourceMetrics) == 0 {
		return nil, CodeUnsupported, "mapping lists no source metrics"
	}
	binding := ""
	if req := m.SourceScopeRequirement; req != nil {
		// Render succeeded, so the binding exists.
		binding = e.Render.SourceBindings[req.Channel].Selector()
	}
	sels := make([]string, len(m.SourceMetrics))
	for i, name := range m.SourceMetrics {
		sels[i] = "__name__=" + scope.Quote(name) + binding
	}
	return sels, "", ""
}

// runPresenceJobs runs every job with at most Concurrency in flight. It
// returns the context error if ctx ends before all jobs finish.
func (e *Engine) runPresenceJobs(ctx context.Context, jobs []presenceJob, batches [][]string, at time.Time, lookback time.Duration) ([]presenceAnswer, error) {
	answers := make([]presenceAnswer, len(jobs))
	done := make(chan struct{}, len(jobs))
	slots := make(chan struct{}, e.concurrency())
	for i, j := range jobs {
		go func() {
			defer func() { done <- struct{}{} }()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				answers[i].err = ctx.Err()
				return
			}
			defer func() { <-slots }()
			answers[i] = e.queryPresence(ctx, presenceQuery(j.selector, batches[j.batch], lookback), at)
		}()
	}
	for range jobs {
		<-done
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return answers, nil
}

// queryPresence runs one presence query and collects the clusters it names.
func (e *Engine) queryPresence(ctx context.Context, q string, at time.Time) presenceAnswer {
	res, err := e.Querier.Query(ctx, q, at)
	if err != nil {
		return presenceAnswer{err: err}
	}
	a := presenceAnswer{clusters: map[string]bool{}}
	for _, s := range res.Samples {
		if c := s.Labels["cluster"]; c != "" && s.Value > 0 {
			a.clusters[c] = true
		}
	}
	return a
}

// presenceQuery counts, per cluster, the series of selector seen in the
// lookback window.
func presenceQuery(selector string, batch []string, lookback time.Duration) string {
	return fmt.Sprintf("count by (cluster) (last_over_time({%s,%s}[%s]))", selector, scope.MatchAny("cluster", batch), render.Duration(lookback))
}

// clusterNames returns the distinct cluster names in input order. A blank
// name, or no clusters at all, is an empty scope.
func clusterNames(clusters []scope.Cluster) ([]string, error) {
	if len(clusters) == 0 {
		return nil, fmt.Errorf("rosetta: %w: no clusters", scope.ErrEmptyScope)
	}
	var names []string
	for _, c := range clusters {
		if c.Name == "" {
			return nil, fmt.Errorf("rosetta: %w: blank cluster name", scope.ErrEmptyScope)
		}
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	return names, nil
}
