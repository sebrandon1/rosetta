// Package thanos runs PromQL instant queries against a Thanos (or Prometheus)
// query API, and provides a fixture-backed Querier for offline tests.
package thanos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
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

// Querier runs an instant query at time at.
type Querier interface {
	Query(ctx context.Context, promql string, at time.Time) (Result, error)
}

// Client queries the /api/v1/query endpoint over HTTP.
type Client struct {
	// BaseURL is the query API root, e.g. https://thanos-querier:9091.
	BaseURL string
	// HTTP is the client to use; it should carry the TLS config. Nil means http.DefaultClient.
	HTTP *http.Client
	// Token, when set, is sent as a bearer token.
	Token string
}

// Query implements Querier. It asks Thanos for raw (non-downsampled) data and
// to fail rather than return a partial response, so a missing store can't
// silently drop series.
func (c *Client) Query(ctx context.Context, promql string, at time.Time) (Result, error) {
	params := url.Values{
		"query":                 {promql},
		"time":                  {strconv.FormatFloat(float64(at.UnixMilli())/1000, 'f', 3, 64)},
		"partial_response":      {"false"},
		"max_source_resolution": {"0s"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/api/v1/query",
		strings.NewReader(params.Encode()))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return Result{}, err
	}
	res, err := Parse(body)
	if err != nil && resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("thanos HTTP %d: %w", resp.StatusCode, err)
	}
	return res, err
}

// ErrQuery is returned when the API reports an error status.
var ErrQuery = errors.New("query failed")

type apiResponse struct {
	Status    string   `json:"status"`
	ErrorType string   `json:"errorType"`
	Error     string   `json:"error"`
	Warnings  []string `json:"warnings"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// Parse decodes a Prometheus HTTP API instant query response body.
func Parse(body []byte) (Result, error) {
	var r apiResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return Result{}, fmt.Errorf("decode response: %w", err)
	}
	if r.Status != "success" {
		return Result{}, fmt.Errorf("%w: %s: %s", ErrQuery, r.ErrorType, r.Error)
	}
	if r.Data.ResultType != "vector" {
		return Result{}, fmt.Errorf("%w: result type %q, want vector", ErrQuery, r.Data.ResultType)
	}
	out := Result{Warnings: r.Warnings, Samples: make([]Sample, 0, len(r.Data.Result))}
	for _, s := range r.Data.Result {
		ts, ok := s.Value[0].(float64)
		if !ok {
			return Result{}, fmt.Errorf("decode response: bad timestamp %v", s.Value[0])
		}
		vs, ok := s.Value[1].(string)
		if !ok {
			return Result{}, fmt.Errorf("decode response: bad value %v", s.Value[1])
		}
		v, err := strconv.ParseFloat(vs, 64)
		if err != nil {
			return Result{}, fmt.Errorf("decode response: %w", err)
		}
		out.Samples = append(out.Samples, Sample{
			Labels:    s.Metric,
			Value:     v,
			Timestamp: time.UnixMilli(int64(ts * 1000)).UTC(),
		})
	}
	return out, nil
}
