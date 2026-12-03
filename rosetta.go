// Package rosetta translates O-RAN O2IMS performance measurement requests into
// PromQL against ACM Observability's Thanos, and translates the results back
// into O-RAN PerformanceMeasurementRecords.
//
// It implements the core loop of the oran-o2ims Performance API proposal,
// section 5.8.4: resolve scope -> render each mapping -> query -> validate per
// the catalog's resultHandling -> project each series to an inventory resource.
package rosetta

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/overrides"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
	"github.com/sebrandon1/rosetta/validate"
)

// Code classifies a Rejection or Diagnostic.
type Code string

// Rejection codes. Each says why a mapping produced no records for a cluster.
const (
	CodeDataUnavailable   Code = "DATA_UNAVAILABLE"
	CodeAmbiguousSeries   Code = "AMBIGUOUS_SERIES"
	CodeDisabled          Code = "DISABLED"
	CodeUnsupported       Code = "UNSUPPORTED"
	CodeUnresolvedBinding Code = "UNRESOLVED_SOURCE_BINDING"
	CodeEmptyScope        Code = "EMPTY_SCOPE"
	CodeQueryFailed       Code = "QUERY_FAILED"
	CodeUnknownDefinition Code = "UNKNOWN_DEFINITION"
	CodeResolverFailed    Code = "RESOLVER_FAILED"
	CodeNoSeriesResolved  Code = "NO_SERIES_RESOLVED"
)

// Diagnostic codes raised by the engine itself. Validation diagnostics keep
// the codes from package validate.
const (
	CodeQueryWarning          Code = "QUERY_WARNING"
	CodeUnresolvedIdentity    Code = "UNRESOLVED_IDENTITY"
	CodeIdentityAggregation   Code = "IDENTITY_AGGREGATION_DROPPED"
	CodeSampleTimeUnavailable Code = "SOURCE_SAMPLE_TIME_UNAVAILABLE"
	CodeDuplicateSample       Code = "DUPLICATE_SAMPLE_SUPPRESSED"
	CodeInputTimeSkew         Code = "INPUT_TIME_SKEW"
)

// ErrIncompleteEngine is returned when an Engine is missing a required field.
var ErrIncompleteEngine = errors.New("incomplete engine")

// Engine evaluates measurement requests.
type Engine struct {
	Catalog  *catalog.Catalog
	Querier  thanos.Querier
	Resolver project.Resolver
	Render   render.Options
	// CaptureSourceSampleTime fills Record.SourceSampleTime with the last
	// sample the source produced, recovered with a short range read of the
	// same expression.
	CaptureSourceSampleTime bool
	// SuppressDuplicateSamples drops a record whose source sample time has not
	// changed since the previous evaluation of the same definition and
	// resource. It implies CaptureSourceSampleTime.
	SuppressDuplicateSamples bool
	// CheckSampleCoherence compares the latest sample time of each source
	// metric for mappings with more than one source. It costs one range read
	// per source metric.
	CheckSampleCoherence bool
	// SkipIncoherentInputs withholds records when CheckSampleCoherence finds
	// inputs farther apart than the tolerance. Without it the measure is
	// evaluated and only a diagnostic is reported.
	SkipIncoherentInputs bool
	// Units controls how percent and ratio values are reported. The zero value
	// keeps the source unit.
	Units validate.Options
	// Concurrency is the number of queries Evaluate runs at once. Zero or one
	// runs them sequentially; above one, Querier and Resolver must be safe for
	// concurrent use.
	Concurrency int

	sourceMu   sync.Mutex
	sourceSeen map[string]time.Time
}

// validate reports the first missing required field.
func (e *Engine) validate() error {
	switch {
	case e.Catalog == nil:
		return fmt.Errorf("rosetta: %w: Catalog", ErrIncompleteEngine)
	case e.Querier == nil:
		return fmt.Errorf("rosetta: %w: Querier", ErrIncompleteEngine)
	case e.Resolver == nil:
		return fmt.Errorf("rosetta: %w: Resolver", ErrIncompleteEngine)
	}
	return nil
}

// NewDefaultCatalog loads the vendored oran-o2ims#5313 catalog with rosetta's
// overrides applied.
func NewDefaultCatalog() (*catalog.Catalog, error) {
	c, err := catalog.Load()
	if err != nil {
		return nil, err
	}
	ov, err := overrides.Default()
	if err != nil {
		return nil, err
	}
	if err := overrides.Apply(c, ov); err != nil {
		return nil, err
	}
	return c, nil
}

// Request is one evaluation: which measures, over which clusters, at what time.
type Request struct {
	JobID         string
	DefinitionIDs []string
	Clusters      []scope.Cluster
	At            time.Time
	// Range turns the request into a range read: one record per series per
	// grid step instead of a single instant. It requires a RangeQuerier.
	Range *Range
}

// Range is a reporting interval.
type Range struct {
	Start time.Time
	End   time.Time
	Step  time.Duration
}

// grid returns the evaluation timestamps, Start through End inclusive.
func (r Range) grid() ([]time.Time, error) {
	if r.Step <= 0 {
		return nil, errors.New("rosetta: range step must be positive")
	}
	if r.End.Before(r.Start) {
		return nil, errors.New("rosetta: range end is before start")
	}
	var out []time.Time
	for t := r.Start; !t.After(r.End); t = t.Add(r.Step) {
		out = append(out, t)
	}
	return out, nil
}

// Rejection says why a mapping yielded no records for one cluster.
type Rejection struct {
	DefinitionID string
	Name         string
	Cluster      string
	Code         Code
	Detail       string
}

// Diagnostic is a non-fatal note about one mapping and cluster.
type Diagnostic Rejection

// Result is the outcome of an evaluation.
type Result struct {
	Records     []project.Record
	Rejections  []Rejection
	Diagnostics []Diagnostic
}

// Outcome is one step's contribution to a stream: one mapping evaluated on
// one cluster. A range read puts every grid record for that pair in one
// Outcome.
type Outcome struct {
	DefinitionID string
	Name         string
	Cluster      string
	Records      []project.Record
	Rejections   []Rejection
	Diagnostics  []Diagnostic
}

// reject records why this outcome yielded no records.
func (o *Outcome) reject(code Code, detail string) {
	o.Rejections = append(o.Rejections, Rejection{o.DefinitionID, o.Name, o.Cluster, code, detail})
}

// note records a non-fatal diagnostic for this outcome.
func (o *Outcome) note(code Code, detail string) {
	o.Diagnostics = append(o.Diagnostics, Diagnostic{o.DefinitionID, o.Name, o.Cluster, code, detail})
}

// noteIdentityAggregation warns when the rendered expression aggregates away
// a label that identifies the resource.
func noteIdentityAggregation(o *Outcome, query string, m *catalog.Mapping) {
	dropped := render.CheckIdentityAggregation(query, m.IdentityLabels)
	if len(dropped) == 0 {
		return
	}
	o.note(CodeIdentityAggregation, fmt.Sprintf("outermost aggregation drops identity labels %v", dropped))
}

// checkInputSkew compares the latest sample of every source metric of a
// multi-input mapping. It reports a diagnostic beyond the tolerance and
// returns true when records should be withheld.
func (e *Engine) checkInputSkew(ctx context.Context, p prepared, at time.Time, o *Outcome) bool {
	m := p.step.m
	if !e.CheckSampleCoherence || len(m.SourceMetrics) < 2 {
		return false
	}
	rq, ok := e.Querier.(thanos.RangeQuerier)
	if !ok {
		return false
	}
	interval := e.Render.Interval()
	latest := make([]time.Time, len(m.SourceMetrics))
	for i, metric := range m.SourceMetrics {
		query := "__name__=" + scope.Quote(metric) + "," + scope.MatchAny("cluster", []string{o.Cluster})
		rr, err := rq.QueryRange(ctx, "{"+query+"}", at.Add(-2*interval), at, interval)
		if err != nil {
			return false
		}
		var newest time.Time
		for _, matrix := range rr.Series {
			for _, point := range matrix.Points {
				if point.Timestamp.After(newest) {
					newest = point.Timestamp
				}
			}
		}
		if newest.IsZero() {
			return false
		}
		latest[i] = newest
	}
	lo, hi := latest[0], latest[0]
	for _, tm := range latest[1:] {
		if tm.Before(lo) {
			lo = tm
		}
		if tm.After(hi) {
			hi = tm
		}
	}
	skew := hi.Sub(lo)
	tolerance := e.Units.SkewTolerance()
	if skew <= tolerance {
		return false
	}
	parts := make([]string, len(m.SourceMetrics))
	for i, metric := range m.SourceMetrics {
		parts[i] = fmt.Sprintf("%s=%s", metric, latest[i].UTC().Format(time.RFC3339))
	}
	o.note(CodeInputTimeSkew, fmt.Sprintf("source samples span %s (tolerance %s): %s",
		skew, tolerance, strings.Join(parts, ", ")))
	return e.SkipIncoherentInputs
}

// unknownDefinitionOutcome is the outcome for a definition ID the catalog
// does not have.
func unknownDefinitionOutcome(id string) Outcome {
	return Outcome{DefinitionID: id, Rejections: []Rejection{{DefinitionID: id, Code: CodeUnknownDefinition}}}
}

// rejectedByDefinition yields one rejection outcome per requested definition,
// stopping if the caller breaks out.
func rejectedByDefinition(ids []string, code Code, detail string, yield func(Outcome, error) bool) {
	for _, id := range ids {
		o := Outcome{DefinitionID: id, Rejections: []Rejection{{DefinitionID: id, Code: code, Detail: detail}}}
		if !yield(o, nil) {
			return
		}
	}
}

// Evaluate runs req and returns everything at once. Per-mapping problems
// become Rejections. An Engine missing a required field returns
// ErrIncompleteEngine, and a cancelled context returns the context error.
// When req.Range is set the query is a range read and every series yields one
// record per grid step that has a sample. Evaluate drains EvaluateStream, so
// both produce the same records in the same order.
func (e *Engine) Evaluate(ctx context.Context, req Request) (Result, error) {
	var res Result
	for o, err := range e.EvaluateStream(ctx, req) {
		if err != nil {
			return res, err
		}
		res.Rejections = append(res.Rejections, o.Rejections...)
		res.Diagnostics = append(res.Diagnostics, o.Diagnostics...)
		res.Records = append(res.Records, o.Records...)
	}
	return res, nil
}

// QueryCount returns the number of distinct queries req would issue. It
// renders the request and sends nothing, so it can size a job before it runs.
func (e *Engine) QueryCount(req Request) int {
	if e.Catalog == nil {
		return 0
	}
	seen := make(map[queryKey]bool)
	for _, p := range e.prepare(req) {
		if p.step.m == nil || p.renderErr != nil {
			continue
		}
		seen[queryKey{p.step.c.ScopeName(), p.q}] = true
	}
	return len(seen)
}

// EvaluateStream yields one Outcome per (mapping, cluster) in request order:
// mapping order, then cluster order. Outcomes arrive as their query completes;
// a slow mapping does not delay the ones behind it beyond that ordering.
//
// Iteration stops when the request finishes, when ctx is cancelled, or when
// the caller breaks out of the loop; breaking out cancels in-flight queries.
//
// Querier and Resolver must be safe for concurrent use when Engine.Concurrency
// is above one. Mappings that render the same PromQL on the same cluster share
// a single query.
func (e *Engine) EvaluateStream(ctx context.Context, req Request) iter.Seq2[Outcome, error] {
	return func(yield func(Outcome, error) bool) {
		e.stream(ctx, req, yield)
	}
}

// stream is the body of EvaluateStream.
func (e *Engine) stream(ctx context.Context, req Request, yield func(Outcome, error) bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := e.validate(); err != nil {
		yield(Outcome{}, err)
		return
	}
	if req.Range != nil {
		e.streamRange(ctx, req, yield)
		return
	}
	if len(req.Clusters) == 0 {
		rejectedByDefinition(req.DefinitionIDs, CodeEmptyScope, "no clusters in scope", yield)
		return
	}

	preps := e.prepare(req)
	futures, index := e.startQueries(ctx, preps, req.At)
	// Each future is read once; mappings that share a query reuse the result.
	shared := make([]queryResult, len(futures))
	ready := make([]bool, len(futures))
	for _, p := range preps {
		if err := ctx.Err(); err != nil {
			yield(Outcome{}, err)
			return
		}
		var (
			outs []Outcome
			err  error
		)
		switch {
		case p.step.m == nil:
			outs = []Outcome{unknownDefinitionOutcome(p.step.id)}
		case p.renderErr != nil:
			o := newOutcome(p.step)
			o.Rejections = append(o.Rejections, Rejection{p.step.id, p.step.m.Name, p.step.c.ScopeName(), renderCode(p.renderErr), p.renderErr.Error()})
			outs = []Outcome{o}
		default:
			i := index[queryKey{p.step.c.ScopeName(), p.q}]
			if !ready[i] {
				shared[i] = <-futures[i]
				ready[i] = true
			}
			if err := ctx.Err(); err != nil {
				yield(Outcome{}, err)
				return
			}
			outs, err = e.evaluatePrepared(ctx, req, p, shared[i])
		}
		if err != nil {
			yield(Outcome{}, err)
			return
		}
		for i := range outs {
			if err == nil && p.step.m != nil && p.renderErr == nil {
				noteIdentityAggregation(&outs[i], p.q, p.step.m)
			}
			if !yield(outs[i], nil) {
				return
			}
		}
	}
}

// step is one mapping-and-cluster evaluation, or an unknown definition.
type step struct {
	m  *catalog.Mapping
	c  scope.Cluster
	id string
}

// prepared is a step with its query rendered. Rendering is cheap and pure, so
// it happens once, before any query is sent.
type prepared struct {
	step      step
	q         string
	renderErr error
}

// prepare renders every step. Steps that cannot render are kept so they can be
// reported in request order.
func (e *Engine) prepare(req Request) []prepared {
	preps := make([]prepared, 0, len(req.DefinitionIDs)*len(req.Clusters))
	for _, id := range req.DefinitionIDs {
		m, ok := e.Catalog.ByID(id)
		if !ok {
			preps = append(preps, prepared{step: step{id: id}})
			continue
		}
		for _, c := range req.Clusters {
			p := prepared{step: step{m: m, c: c, id: id}}
			p.q, p.renderErr = render.Render(m, c, e.Render)
			preps = append(preps, p)
		}
	}
	return preps
}

// queryKey identifies one Thanos query. The rendered PromQL already carries
// the cluster matcher; the name is kept so two clusters can never collide
// through an identical template.
type queryKey struct {
	cluster string
	query   string
}

// queryResult is the outcome of one unique query.
type queryResult struct {
	result thanos.Result
	err    error
}

// startQueries launches one query per unique (cluster, rendered query), up to
// Concurrency at a time, and returns a future per key. Mappings that render
// identical PromQL therefore cost one round trip between them. Each future
// has a buffer of one, so a caller that stops early still lets the goroutine
// finish and exit.
func (e *Engine) startQueries(ctx context.Context, preps []prepared, at time.Time) ([]chan queryResult, map[queryKey]int) {
	index := make(map[queryKey]int)
	var keys []queryKey
	for _, p := range preps {
		if p.step.m == nil || p.renderErr != nil {
			continue
		}
		k := queryKey{p.step.c.Name, p.q}
		if _, ok := index[k]; ok {
			continue
		}
		index[k] = len(keys)
		keys = append(keys, k)
	}
	futures := make([]chan queryResult, len(keys))
	slots := make(chan struct{}, e.concurrency())
	for i := range keys {
		futures[i] = make(chan queryResult, 1)
		go func(i int) {
			slots <- struct{}{}
			defer func() { <-slots }()
			result, err := e.Querier.Query(ctx, keys[i].query, at)
			futures[i] <- queryResult{result: result, err: err}
		}(i)
	}
	return futures, index
}

// newOutcome fills the identifying fields of an Outcome.
func newOutcome(s step) Outcome {
	o := Outcome{DefinitionID: s.id, Cluster: s.c.Name}
	if s.m != nil {
		o.DefinitionID = s.m.DefinitionID
		o.Name = s.m.Name
	}
	return o
}

// evaluatePrepared validates and projects one step against its shared query
// result.
func (e *Engine) evaluatePrepared(ctx context.Context, req Request, p prepared, qr queryResult) ([]Outcome, error) {
	m := p.step.m
	names := p.step.c.Clusters()
	fail := func(code Code, detail string) []Outcome {
		outs := make([]Outcome, 0, len(names))
		for _, name := range names {
			o := newOutcome(step{m: m, c: scope.Cluster{Name: name, Nodes: p.step.c.Nodes}, id: p.step.id})
			o.reject(code, detail)
			outs = append(outs, o)
		}
		return outs
	}

	if qr.err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return fail(CodeQueryFailed, qr.err.Error()), nil
	}
	if len(qr.result.Samples) == 0 {
		outs := fail(CodeDataUnavailable, "query returned no series")
		for i := range outs {
			for _, w := range qr.result.Warnings {
				outs[i].note(CodeQueryWarning, w)
			}
		}
		return outs, nil
	}
	if len(names) == 1 {
		o := newOutcome(p.step)
		for _, w := range qr.result.Warnings {
			o.note(CodeQueryWarning, w)
		}
		return []Outcome{e.evaluateSamples(ctx, req, p, o, m, qr.result.Samples)}, nil
	}

	inScope := make(map[string]bool, len(names))
	for _, name := range names {
		inScope[name] = true
	}
	groups := make(map[string][]thanos.Sample, len(names))
	for _, s := range qr.result.Samples {
		name := s.Labels["cluster"]
		if !inScope[name] {
			name = names[0]
		}
		groups[name] = append(groups[name], s)
	}
	outs := make([]Outcome, 0, len(names))
	for _, name := range names {
		o := newOutcome(step{m: m, c: scope.Cluster{Name: name, Nodes: p.step.c.Nodes}, id: p.step.id})
		for _, w := range qr.result.Warnings {
			o.note(CodeQueryWarning, w)
		}
		if len(groups[name]) == 0 {
			o.reject(CodeDataUnavailable, "query returned no series for this cluster")
			outs = append(outs, o)
			continue
		}
		outs = append(outs, e.evaluateSamples(ctx, req, p, o, m, groups[name]))
	}
	return outs, nil
}

// evaluateSamples validates, projects and diagnoses one cluster's samples.
func (e *Engine) evaluateSamples(ctx context.Context, req Request, p prepared, o Outcome, m *catalog.Mapping, samples []thanos.Sample) Outcome {
	series, diags, err := validate.NormalizeWith(m, e.Catalog.Unit(m), samples, e.Units)
	for _, d := range diags {
		o.note(Code(d.Code), d.Message)
	}
	if err != nil {
		o.reject(CodeAmbiguousSeries, err.Error())
		return o
	}
	if len(series) == 0 {
		o.reject(CodeDataUnavailable, "no valid series after validation")
		return o
	}
	if e.CaptureSourceSampleTime || e.SuppressDuplicateSamples {
		e.annotateSampleTimes(ctx, p, req.At, series, &o)
	}
	if e.checkInputSkew(ctx, p, req.At, &o) {
		return o
	}
	recs, unresolved, err := project.Project(ctx, e.Resolver, req.JobID, m, series)
	if err != nil {
		o.reject(CodeResolverFailed, err.Error())
		return o
	}
	for _, u := range unresolved {
		o.note(CodeUnresolvedIdentity, fmt.Sprint(u.Identity))
	}
	if len(recs) == 0 {
		o.reject(CodeNoSeriesResolved, fmt.Sprintf("%d series, none matched inventory", len(unresolved)))
		return o
	}
	if e.SuppressDuplicateSamples {
		recs = e.dropUnchangedSamples(m, recs)
		if len(recs) == 0 {
			o.note(CodeDuplicateSample, "every record repeats its previous source sample")
			return o
		}
	}
	o.Records = recs
	return o
}

// annotateSampleTimes recovers each series' last source sample time with a
// short range read of the same expression. A querier without range support
// leaves the time unset and records a diagnostic.
func (e *Engine) annotateSampleTimes(ctx context.Context, p prepared, at time.Time, series []validate.Series, o *Outcome) {
	rq, ok := e.Querier.(thanos.RangeQuerier)
	if !ok {
		o.note(CodeSampleTimeUnavailable, "querier does not support range reads")
		return
	}
	lookback := 2 * e.Render.Interval()
	if lookback < 15*time.Minute {
		lookback = 15 * time.Minute
	}
	rr, err := rq.QueryRange(ctx, p.q, at.Add(-lookback), at, e.Render.Interval())
	if err != nil {
		if ctx.Err() == nil {
			o.note(CodeSampleTimeUnavailable, err.Error())
		}
		return
	}
	latest := make(map[string]time.Time, len(rr.Series))
	for _, matrix := range rr.Series {
		key := identityKey(p.step.m.IdentityLabels, matrix.Labels)
		if key == "" {
			continue
		}
		for _, point := range matrix.Points {
			if t, ok := latest[key]; !ok || point.Timestamp.After(t) {
				latest[key] = point.Timestamp
			}
		}
	}
	for i := range series {
		if t, ok := latest[identityKey(p.step.m.IdentityLabels, series[i].Identity)]; ok {
			sampleTime := t
			series[i].SourceSampleTime = &sampleTime
		}
	}
}

// dropUnchangedSamples keeps the records whose source sample advanced since
// the previous evaluation of the same definition and resource.
func (e *Engine) dropUnchangedSamples(m *catalog.Mapping, recs []project.Record) []project.Record {
	e.sourceMu.Lock()
	defer e.sourceMu.Unlock()
	if e.sourceSeen == nil {
		e.sourceSeen = map[string]time.Time{}
	}
	kept := recs[:0]
	for _, rec := range recs {
		if rec.SourceSampleTime == nil {
			kept = append(kept, rec)
			continue
		}
		key := m.DefinitionID + "\x00" + recordKey(rec)
		if prev, seen := e.sourceSeen[key]; seen && prev.Equal(*rec.SourceSampleTime) {
			continue
		}
		e.sourceSeen[key] = *rec.SourceSampleTime
		kept = append(kept, rec)
	}
	return kept
}

// recordKey identifies a record within a definition: its resource plus its
// dimensions, so per-pod or per-device observations are not collapsed.
func recordKey(rec project.Record) string {
	keys := make([]string, 0, len(rec.MeasurementDimensions))
	for k := range rec.MeasurementDimensions {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(rec.ResourceID)
	for _, k := range keys {
		b.WriteByte(0)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(rec.MeasurementDimensions[k])
	}
	return b.String()
}

// identityKey joins the identity label values of a series in a stable order.
func identityKey(labels []string, values map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	parts := make([]string, len(labels))
	for i, label := range labels {
		v, ok := values[label]
		if !ok {
			return ""
		}
		parts[i] = v
	}
	return strings.Join(parts, "\x00")
}

// concurrency returns the number of queries to run at once.
func (e *Engine) concurrency() int {
	if e.Concurrency < 1 {
		return 1
	}
	return e.Concurrency
}

// streamRange is the range-read side of EvaluateStream. One Outcome per
// (mapping, cluster) holds every grid record for that pair.
func (e *Engine) streamRange(ctx context.Context, req Request, yield func(Outcome, error) bool) {
	grid, err := req.Range.grid()
	if err != nil {
		yield(Outcome{}, err)
		return
	}
	rq, ok := e.Querier.(thanos.RangeQuerier)
	if !ok {
		rejectedByDefinition(req.DefinitionIDs, CodeUnsupported, "querier does not support range reads", yield)
		return
	}
	if len(req.Clusters) == 0 {
		rejectedByDefinition(req.DefinitionIDs, CodeEmptyScope, "no clusters in scope", yield)
		return
	}
	for _, id := range req.DefinitionIDs {
		m, ok := e.Catalog.ByID(id)
		if !ok {
			if !yield(unknownDefinitionOutcome(id), nil) {
				return
			}
			continue
		}
		for _, c := range req.Clusters {
			if err := ctx.Err(); err != nil {
				yield(Outcome{}, err)
				return
			}
			outs, err := e.evaluateRangeOne(ctx, req, rq, m, c, grid)
			if err != nil {
				yield(Outcome{}, err)
				return
			}
			for _, o := range outs {
				if !yield(o, nil) {
					return
				}
			}
		}
	}
}

// evaluateRangeOne queries one mapping over the grid and emits one record per
// series per grid step that has a sample.
func (e *Engine) evaluateRangeOne(ctx context.Context, req Request, rq thanos.RangeQuerier, m *catalog.Mapping, c scope.Cluster, grid []time.Time) ([]Outcome, error) {
	names := c.Clusters()
	fail := func(code Code, detail string) []Outcome {
		outs := make([]Outcome, 0, len(names))
		for _, name := range names {
			o := newOutcome(step{m: m, c: scope.Cluster{Name: name, Nodes: c.Nodes}})
			o.reject(code, detail)
			outs = append(outs, o)
		}
		return outs
	}
	q, err := render.Render(m, c, e.Render)
	if err != nil {
		return fail(renderCode(err), err.Error()), nil
	}
	rr, err := rq.QueryRange(ctx, q, grid[0], grid[len(grid)-1], req.Range.Step)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return fail(CodeQueryFailed, err.Error()), nil
	}
	if len(rr.Series) == 0 {
		outs := fail(CodeDataUnavailable, "query returned no series")
		for i := range outs {
			for _, w := range rr.Warnings {
				outs[i].note(CodeQueryWarning, w)
			}
		}
		return outs, nil
	}
	if len(names) == 1 {
		o := newOutcome(step{m: m, c: scope.Cluster{Name: names[0], Nodes: c.Nodes}})
		for _, w := range rr.Warnings {
			o.note(CodeQueryWarning, w)
		}
		outs := []Outcome{e.evaluateRangeSeries(ctx, req, o, m, rr.Series, grid)}
		for i := range outs {
			noteIdentityAggregation(&outs[i], q, m)
		}
		return outs, nil
	}

	inScope := make(map[string]bool, len(names))
	for _, name := range names {
		inScope[name] = true
	}
	groups := make(map[string][]thanos.Matrix, len(names))
	for _, matrix := range rr.Series {
		name := matrix.Labels["cluster"]
		if !inScope[name] {
			name = names[0]
		}
		groups[name] = append(groups[name], matrix)
	}
	outs := make([]Outcome, 0, len(names))
	for _, name := range names {
		o := newOutcome(step{m: m, c: scope.Cluster{Name: name, Nodes: c.Nodes}})
		for _, w := range rr.Warnings {
			o.note(CodeQueryWarning, w)
		}
		if len(groups[name]) == 0 {
			o.reject(CodeDataUnavailable, "query returned no series for this cluster")
			outs = append(outs, o)
			continue
		}
		outs = append(outs, e.evaluateRangeSeries(ctx, req, o, m, groups[name], grid))
	}
	for i := range outs {
		noteIdentityAggregation(&outs[i], q, m)
	}
	return outs, nil
}

// evaluateRangeSeries projects one cluster's matrices over the grid.
func (e *Engine) evaluateRangeSeries(ctx context.Context, req Request, o Outcome, m *catalog.Mapping, matrix []thanos.Matrix, grid []time.Time) Outcome {
	gaps := make([]int, len(matrix))
	for _, at := range grid {
		samples := make([]thanos.Sample, 0, len(matrix))
		for j, ms := range matrix {
			if s, ok := sampleAt(ms.Points, at); ok {
				samples = append(samples, s)
			} else {
				gaps[j]++
			}
		}
		if len(samples) == 0 {
			o.note(CodeDataUnavailable, fmt.Sprintf("no series has a sample at %s", at.UTC().Format(time.RFC3339)))
			continue
		}
		series, diags, err := validate.NormalizeWith(m, e.Catalog.Unit(m), samples, e.Units)
		for _, d := range diags {
			o.note(Code(d.Code), d.Message)
		}
		if err != nil {
			o.reject(CodeAmbiguousSeries, err.Error())
			return o
		}
		recs, unresolved, err := project.Project(ctx, e.Resolver, req.JobID, m, series)
		if err != nil {
			o.reject(CodeResolverFailed, err.Error())
			return o
		}
		for _, u := range unresolved {
			o.note(CodeUnresolvedIdentity, fmt.Sprint(u.Identity))
		}
		o.Records = append(o.Records, recs...)
	}

	for j, ms := range matrix {
		if gaps[j] > 0 {
			o.note(CodeDataUnavailable, fmt.Sprintf("series %v missing %d of %d grid points", ms.Labels, gaps[j], len(grid)))
		}
	}
	if len(o.Records) == 0 {
		o.reject(CodeNoSeriesResolved, "no grid step produced a record")
	}
	return o
}

// sampleAt returns the sample whose timestamp is exactly at, if any.
func sampleAt(points []thanos.Sample, at time.Time) (thanos.Sample, bool) {
	for _, p := range points {
		if p.Timestamp.Equal(at) {
			return p, true
		}
	}
	return thanos.Sample{}, false
}

func renderCode(err error) Code {
	switch {
	case errors.Is(err, render.ErrDisabled):
		return CodeDisabled
	case errors.Is(err, render.ErrUnresolvedSourceBinding):
		return CodeUnresolvedBinding
	case errors.Is(err, scope.ErrEmptyScope):
		return CodeEmptyScope
	default:
		return CodeUnsupported
	}
}
