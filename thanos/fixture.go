package thanos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrNoFixture means the fixture set has no response for the query.
var ErrNoFixture = errors.New("no fixture for query")

// Fixture replays canned API responses keyed by the exact PromQL string.
// It ignores the evaluation time.
type Fixture map[string]json.RawMessage

// LoadFixture reads a JSON object mapping PromQL to an API response body.
func LoadFixture(path string) (Fixture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f Fixture
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("parse fixture %s: %w", path, err)
	}
	return f, nil
}

// body returns the canned response for promql.
func (f Fixture) body(promql string) (json.RawMessage, error) {
	body, ok := f[promql]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoFixture, promql)
	}
	return body, nil
}

// Query implements Querier.
func (f Fixture) Query(ctx context.Context, promql string, _ time.Time) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	body, err := f.body(promql)
	if err != nil {
		return Result{}, err
	}
	return Parse(body)
}

// QueryRange implements RangeQuerier. It replays the same fixture entries as
// Query, decoded as a matrix.
func (f Fixture) QueryRange(ctx context.Context, promql string, _, _ time.Time, _ time.Duration) (RangeResult, error) {
	if err := ctx.Err(); err != nil {
		return RangeResult{}, err
	}
	body, err := f.body(promql)
	if err != nil {
		return RangeResult{}, err
	}
	return ParseRange(body)
}
