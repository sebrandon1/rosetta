// Package thanos runs PromQL instant queries against a Thanos (or Prometheus)
// query API, and provides a fixture-backed Querier for offline tests.
package thanos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/go-toolbox/retry"
)

// Sample is one series from an instant-vector result.
type Sample struct {
	Labels    map[string]string
	Value     float64
	Timestamp time.Time
}

// Result is an instant query result.
type Result struct {
	Samples  []Sample
	Warnings []string
}

// defaultHTTP is shared by Clients with no HTTP client, so connections are reused.
var defaultHTTP = httpx.NewHTTPClient(httpx.Options{})

// Querier runs an instant query at time at.
type Querier interface {
	Query(ctx context.Context, promql string, at time.Time) (Result, error)
}

// RangeQuerier runs a query over an interval. Clients that implement it can
// serve range reads; a Querier that does not is rejected by the engine.
type RangeQuerier interface {
	QueryRange(ctx context.Context, promql string, start, end time.Time, step time.Duration) ([]Matrix, error)
}

// Matrix is one series from a range query.
type Matrix struct {
	Labels map[string]string
	Points []Sample
}

// Client queries the /api/v1/query endpoint over HTTP.
type Client struct {
	// BaseURL is the query API root, e.g. https://thanos-querier:9091.
	BaseURL string
	// HTTP carries the TLS config and timeouts. Nil means a default httpx client.
	HTTP *http.Client
	// Token, when set, is sent as a bearer token.
	Token string
	// MaxResponseBytes caps the response body. Zero means httpx.DefaultMaxResponseBytes.
	MaxResponseBytes int64
	// Retry tunes retries of transient failures (429, 5xx, transport errors).
	Retry []retry.HTTPOption
}

// NewClient builds a Client whose HTTP client comes from httpx.NewHTTPClient.
func NewClient(baseURL, token string, opts httpx.Options) *Client { //nolint:gocritic // copied once at construction
	return &Client{BaseURL: baseURL, Token: token, HTTP: httpx.NewHTTPClient(opts)}
}

// Query implements Querier. It asks Thanos for raw (non-downsampled) data and
// to fail rather than return a partial response, so a missing store can't
// silently drop series. Transient failures are retried.
func (c *Client) Query(ctx context.Context, promql string, at time.Time) (Result, error) {
	body, err := c.get(ctx, "query", map[string]string{
		"query":                 promql,
		"time":                  formatTime(at),
		"partial_response":      "false",
		"max_source_resolution": "0s",
	})
	if err != nil {
		return Result{}, err
	}
	return Parse(body)
}

// QueryRange implements RangeQuerier against the /api/v1/query_range endpoint.
func (c *Client) QueryRange(ctx context.Context, promql string, start, end time.Time, step time.Duration) ([]Matrix, error) {
	body, err := c.get(ctx, "query_range", map[string]string{
		"query":                 promql,
		"start":                 formatTime(start),
		"end":                   formatTime(end),
		"step":                  strconv.FormatFloat(step.Seconds(), 'f', 3, 64),
		"partial_response":      "false",
		"max_source_resolution": "0s",
	})
	if err != nil {
		return nil, err
	}
	m, _, err := ParseRange(body)
	return m, err
}

// get runs one API request and returns the response body on a 200.
func (c *Client) get(ctx context.Context, endpoint string, params map[string]string) ([]byte, error) {
	req, err := httpx.NewRequest(ctx, http.MethodGet, httpx.JoinPath(c.BaseURL, "api", "v1", endpoint))
	if err != nil {
		return nil, err
	}
	httpx.AddQueryParams(req, params)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := retry.Do(ctx, hc, req, retryOptions(c.Retry)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := httpx.ReadLimited(resp.Body, c.MaxResponseBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return body, nil
	}
	// Prometheus returns a JSON error body for bad queries; prefer its message.
	if _, perr := Parse(body); errors.Is(perr, ErrQuery) {
		return nil, fmt.Errorf("thanos HTTP %d: %w", resp.StatusCode, perr)
	}
	return nil, httpx.CheckStatus(resp, body)
}

// formatTime renders a timestamp as Prometheus API seconds with milliseconds.
func formatTime(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', 3, 64)
}

// ErrQuery is returned when the API reports an error status.
var ErrQuery = errors.New("query failed")

// retryOptions puts rosetta's defaults first so caller-supplied options win.
// Certificate and DNS failures cannot succeed on retry, so they fail on the
// first attempt instead of costing three.
func retryOptions(caller []retry.HTTPOption) []retry.HTTPOption {
	opts := make([]retry.HTTPOption, 0, len(caller)+1)
	opts = append(opts, retry.WithoutPermanentTransportRetries())
	return append(opts, caller...)
}

// seriesResponse is the Prometheus HTTP API envelope shared by instant and
// range queries. Only the per-series shape differs, so it is generic.
type seriesResponse[R any] struct {
	Status    string   `json:"status"`
	ErrorType string   `json:"errorType"`
	Error     string   `json:"error"`
	Warnings  []string `json:"warnings"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []R    `json:"result"`
	} `json:"data"`
}

// instantSeries is one vector result entry: a single [timestamp, value] pair.
type instantSeries struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

// rangeSeries is one matrix result entry: a list of [timestamp, value] pairs.
type rangeSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

// decodeResponse unmarshals body and enforces the status and result-type
// contract that every Prometheus-compatible endpoint shares.
func decodeResponse[R any](body []byte, wantResultType string) (seriesResponse[R], error) {
	var r seriesResponse[R]
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("decode response: %w", err)
	}
	if r.Status != "success" {
		return r, fmt.Errorf("%w: %s: %s", ErrQuery, r.ErrorType, r.Error)
	}
	if r.Data.ResultType != wantResultType {
		return r, fmt.Errorf("%w: result type %q, want %s", ErrQuery, r.Data.ResultType, wantResultType)
	}
	return r, nil
}

// decodePoint turns one [timestamp, "value"] pair into a Sample.
func decodePoint(labels map[string]string, pair [2]any) (Sample, error) {
	ts, ok := pair[0].(float64)
	if !ok {
		return Sample{}, fmt.Errorf("decode response: bad timestamp %v", pair[0])
	}
	vs, ok := pair[1].(string)
	if !ok {
		return Sample{}, fmt.Errorf("decode response: bad value %v", pair[1])
	}
	v, err := strconv.ParseFloat(vs, 64)
	if err != nil {
		return Sample{}, fmt.Errorf("decode response: %w", err)
	}
	return Sample{Labels: labels, Value: v, Timestamp: time.UnixMilli(int64(ts * 1000)).UTC()}, nil
}

// Parse decodes a Prometheus HTTP API instant query response body.
func Parse(body []byte) (Result, error) {
	r, err := decodeResponse[instantSeries](body, "vector")
	if err != nil {
		return Result{}, err
	}
	out := Result{Warnings: r.Warnings, Samples: make([]Sample, 0, len(r.Data.Result))}
	for _, s := range r.Data.Result {
		sample, err := decodePoint(s.Metric, s.Value)
		if err != nil {
			return Result{}, err
		}
		out.Samples = append(out.Samples, sample)
	}
	return out, nil
}

// ParseRange decodes a Prometheus HTTP API range query response body. The
// warnings are returned alongside the series because a matrix response has no
// other place to carry them.
func ParseRange(body []byte) ([]Matrix, []string, error) {
	r, err := decodeResponse[rangeSeries](body, "matrix")
	if err != nil {
		return nil, nil, err
	}
	out := make([]Matrix, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		m := Matrix{Labels: s.Metric, Points: make([]Sample, 0, len(s.Values))}
		for _, pair := range s.Values {
			sample, err := decodePoint(s.Metric, pair)
			if err != nil {
				return nil, nil, err
			}
			m.Points = append(m.Points, sample)
		}
		out = append(out, m)
	}
	return out, r.Warnings, nil
}
