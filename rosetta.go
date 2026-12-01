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
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/overrides"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
	"github.com/sebrandon1/rosetta/validate"
	"golang.org/x/sync/errgroup"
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
	CodeQueryWarning       Code = "QUERY_WARNING"
	CodeUnresolvedIdentity Code = "UNRESOLVED_IDENTITY"
)

// ErrIncompleteEngine is returned when an Engine is missing a required field.
var ErrIncompleteEngine = errors.New("incomplete engine")

// Engine evaluates measurement requests.
type Engine struct {
	Catalog  *catalog.Catalog
	Querier  thanos.Querier
	Resolver project.Resolver
	Render   render.Options
	// Units controls how percent and ratio values are reported. The zero value
	// keeps the source unit.
	Units validate.Options
	// Concurrency is the number of queries Evaluate runs at once. Zero or one
	// runs them sequentially; above one, Querier and Resolver must be safe for
	// concurrent use.
	Concurrency int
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

// Evaluate runs req. Per-mapping problems become Rejections. An Engine missing
// a required field returns ErrIncompleteEngine, and a cancelled context
// returns the context error. Each mapping is queried once per cluster, never
// across clusters.
func (e *Engine) Evaluate(ctx context.Context, req Request) (Result, error) {
	if err := e.validate(); err != nil {
		return Result{}, err
	}
	if req.Range != nil {
		return e.evaluateRange(ctx, req)
	}
	var res Result
	if len(req.Clusters) == 0 {
		for _, id := range req.DefinitionIDs {
			res.Rejections = append(res.Rejections, Rejection{DefinitionID: id, Code: CodeEmptyScope, Detail: "no clusters in scope"})
		}
		return res, nil
	}
	steps := make([]step, 0, len(req.DefinitionIDs)*len(req.Clusters))
	for _, id := range req.DefinitionIDs {
		m, ok := e.Catalog.ByID(id)
		if !ok {
			steps = append(steps, step{id: id})
			continue
		}
		for _, c := range req.Clusters {
			steps = append(steps, step{m: m, c: c, id: id})
		}
	}
	outcomes, err := e.runSteps(ctx, req, steps)
	if err != nil {
		return res, err
	}
	for _, o := range outcomes {
		res.Rejections = append(res.Rejections, o.rejections...)
		res.Diagnostics = append(res.Diagnostics, o.diagnostics...)
		res.Records = append(res.Records, o.records...)
	}
	return res, nil
}

// step is one mapping-and-cluster evaluation, or an unknown definition.
type step struct {
	m  *catalog.Mapping
	c  scope.Cluster
	id string
}

// outcome is one step's contribution. Workers write only their own index in
// runSteps, so no locking is needed.
type outcome struct {
	records     []project.Record
	rejections  []Rejection
	diagnostics []Diagnostic
}

// runSteps evaluates steps in order, up to Concurrency at a time. Outcomes
// are indexed by step, so merging them keeps the sequential ordering.
func (e *Engine) runSteps(ctx context.Context, req Request, steps []step) ([]outcome, error) {
	outcomes := make([]outcome, len(steps))
	parallel := e.concurrency()
	run := func(ctx context.Context, i int) error {
		if steps[i].m == nil {
			outcomes[i] = outcome{rejections: []Rejection{{DefinitionID: steps[i].id, Code: CodeUnknownDefinition}}}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		o, err := e.evaluateOne(ctx, req, steps[i].m, steps[i].c)
		outcomes[i] = o
		return err
	}
	if parallel <= 1 {
		for i := range steps {
			if err := run(ctx, i); err != nil {
				return outcomes, err
			}
		}
		return outcomes, nil
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for i := range steps {
		g.Go(func() error { return run(gctx, i) })
	}
	return outcomes, g.Wait()
}

// concurrency returns the number of queries to run at once.
func (e *Engine) concurrency() int {
	if e.Concurrency < 1 {
		return 1
	}
	return e.Concurrency
}

func (e *Engine) evaluateOne(ctx context.Context, req Request, m *catalog.Mapping, c scope.Cluster) (outcome, error) {
	var o outcome
	reject := func(code Code, detail string) {
		o.rejections = append(o.rejections, Rejection{m.DefinitionID, m.Name, c.Name, code, detail})
	}
	note := func(code Code, detail string) {
		o.diagnostics = append(o.diagnostics, Diagnostic{m.DefinitionID, m.Name, c.Name, code, detail})
	}

	q, err := render.Render(m, c, e.Render)
	if err != nil {
		reject(renderCode(err), err.Error())
		return o, nil
	}
	qr, err := e.Querier.Query(ctx, q, req.At)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return o, ctxErr
		}
		reject(CodeQueryFailed, err.Error())
		return o, nil
	}
	for _, w := range qr.Warnings {
		note(CodeQueryWarning, w)
	}
	if len(qr.Samples) == 0 {
		reject(CodeDataUnavailable, "query returned no series")
		return o, nil
	}
	series, diags, err := validate.NormalizeWith(m, e.Catalog.Unit(m), qr.Samples, e.Units)
	for _, d := range diags {
		note(Code(d.Code), d.Message)
	}
	if err != nil {
		reject(CodeAmbiguousSeries, err.Error())
		return o, nil
	}
	if len(series) == 0 {
		reject(CodeDataUnavailable, "no valid series after validation")
		return o, nil
	}
	recs, unresolved, err := project.Project(ctx, e.Resolver, req.JobID, m, series)
	if err != nil {
		reject(CodeResolverFailed, err.Error())
		return o, nil
	}
	for _, u := range unresolved {
		note(CodeUnresolvedIdentity, fmt.Sprint(u.Identity))
	}
	if len(recs) == 0 {
		reject(CodeNoSeriesResolved, fmt.Sprintf("%d series, none matched inventory", len(unresolved)))
		return o, nil
	}
	o.records = recs
	return o, nil
}

// evaluateRange serves req as a range read over req.Range. Range reads run in
// request order; Concurrency bounds only the instant path.
func (e *Engine) evaluateRange(ctx context.Context, req Request) (Result, error) {
	var res Result
	grid, err := req.Range.grid()
	if err != nil {
		return Result{}, err
	}
	rq, ok := e.Querier.(thanos.RangeQuerier)
	if !ok {
		for _, id := range req.DefinitionIDs {
			res.Rejections = append(res.Rejections, Rejection{DefinitionID: id, Code: CodeUnsupported, Detail: "querier does not support range reads"})
		}
		return res, nil
	}
	if len(req.Clusters) == 0 {
		for _, id := range req.DefinitionIDs {
			res.Rejections = append(res.Rejections, Rejection{DefinitionID: id, Code: CodeEmptyScope, Detail: "no clusters in scope"})
		}
		return res, nil
	}
	for _, id := range req.DefinitionIDs {
		m, ok := e.Catalog.ByID(id)
		if !ok {
			res.Rejections = append(res.Rejections, Rejection{DefinitionID: id, Code: CodeUnknownDefinition})
			continue
		}
		for _, c := range req.Clusters {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			o, err := e.evaluateRangeOne(ctx, req, rq, m, c, grid)
			if err != nil {
				return res, err
			}
			res.Rejections = append(res.Rejections, o.rejections...)
			res.Diagnostics = append(res.Diagnostics, o.diagnostics...)
			res.Records = append(res.Records, o.records...)
		}
	}
	return res, nil
}

// evaluateRangeOne queries one mapping over the grid and emits one record per
// series per grid step that has a sample.
func (e *Engine) evaluateRangeOne(ctx context.Context, req Request, rq thanos.RangeQuerier, m *catalog.Mapping, c scope.Cluster, grid []time.Time) (outcome, error) {
	var o outcome
	reject := func(code Code, detail string) {
		o.rejections = append(o.rejections, Rejection{m.DefinitionID, m.Name, c.Name, code, detail})
	}
	note := func(code Code, detail string) {
		o.diagnostics = append(o.diagnostics, Diagnostic{m.DefinitionID, m.Name, c.Name, code, detail})
	}

	q, err := render.Render(m, c, e.Render)
	if err != nil {
		reject(renderCode(err), err.Error())
		return o, nil
	}
	matrix, err := rq.QueryRange(ctx, q, grid[0], grid[len(grid)-1], req.Range.Step)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return o, ctxErr
		}
		reject(CodeQueryFailed, err.Error())
		return o, nil
	}
	if len(matrix) == 0 {
		reject(CodeDataUnavailable, "query returned no series")
		return o, nil
	}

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
			note(CodeDataUnavailable, fmt.Sprintf("no series has a sample at %s", at.UTC().Format(time.RFC3339)))
			continue
		}
		series, diags, err := validate.NormalizeWith(m, e.Catalog.Unit(m), samples, e.Units)
		for _, d := range diags {
			note(Code(d.Code), d.Message)
		}
		if err != nil {
			reject(CodeAmbiguousSeries, err.Error())
			return o, nil
		}
		recs, unresolved, err := project.Project(ctx, e.Resolver, req.JobID, m, series)
		if err != nil {
			reject(CodeResolverFailed, err.Error())
			return o, nil
		}
		for _, u := range unresolved {
			note(CodeUnresolvedIdentity, fmt.Sprint(u.Identity))
		}
		o.records = append(o.records, recs...)
	}

	for j, ms := range matrix {
		if gaps[j] > 0 {
			note(CodeDataUnavailable, fmt.Sprintf("series %v missing %d of %d grid points", ms.Labels, gaps[j], len(grid)))
		}
	}
	if len(o.records) == 0 {
		reject(CodeNoSeriesResolved, "no grid step produced a record")
	}
	return o, nil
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
