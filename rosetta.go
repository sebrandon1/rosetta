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
	var res Result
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
			if err := e.evaluateOne(ctx, req, m, c, &res); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

func (e *Engine) evaluateOne(ctx context.Context, req Request, m *catalog.Mapping, c scope.Cluster, res *Result) error {
	reject := func(code Code, detail string) {
		res.Rejections = append(res.Rejections, Rejection{m.DefinitionID, m.Name, c.Name, code, detail})
	}
	note := func(code Code, detail string) {
		res.Diagnostics = append(res.Diagnostics, Diagnostic{m.DefinitionID, m.Name, c.Name, code, detail})
	}

	q, err := render.Render(m, c, e.Render)
	if err != nil {
		reject(renderCode(err), err.Error())
		return nil
	}
	qr, err := e.Querier.Query(ctx, q, req.At)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		reject(CodeQueryFailed, err.Error())
		return nil
	}
	for _, w := range qr.Warnings {
		note(CodeQueryWarning, w)
	}
	if len(qr.Samples) == 0 {
		reject(CodeDataUnavailable, "query returned no series")
		return nil
	}
	series, diags, err := validate.NormalizeWith(m, e.Catalog.Unit(m), qr.Samples, e.Units)
	for _, d := range diags {
		note(Code(d.Code), d.Message)
	}
	if err != nil {
		reject(CodeAmbiguousSeries, err.Error())
		return nil
	}
	if len(series) == 0 {
		reject(CodeDataUnavailable, "no valid series after validation")
		return nil
	}
	recs, unresolved, err := project.Project(ctx, e.Resolver, req.JobID, m, series)
	if err != nil {
		reject(CodeResolverFailed, err.Error())
		return nil
	}
	for _, u := range unresolved {
		note(CodeUnresolvedIdentity, fmt.Sprint(u.Identity))
	}
	if len(recs) == 0 {
		reject(CodeNoSeriesResolved, fmt.Sprintf("%d series, none matched inventory", len(unresolved)))
		return nil
	}
	res.Records = append(res.Records, recs...)
	return nil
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
