// Package thanosmock serves the Prometheus query API from a thanos.Fixture.
// It lets tests and downstream consumers exercise rosetta over HTTP with no
// external dependency, and provides scenario switches for common data faults.
package thanosmock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sebrandon1/rosetta/thanos"
)

// Scenario injects a data fault.
type Scenario struct {
	// AbsentMetrics lists metric-name fragments whose queries return no series.
	AbsentMetrics []string
	// Partial drops every second series and adds a partial-response warning.
	Partial bool
	// RepeatTimestamps makes every range point carry the start timestamp.
	RepeatTimestamps bool
	// Skew shifts every series after the first by this amount.
	Skew time.Duration
}

// Server implements http.Handler for /api/v1/query and /api/v1/query_range.
type Server struct {
	Fixture  thanos.Fixture
	Scenario Scenario
}

// New returns a server over fx with the given scenario.
func New(fx thanos.Fixture, sc Scenario) *Server {
	return &Server{Fixture: fx, Scenario: sc}
}

// ServeHTTP dispatches the two query endpoints.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	query := r.FormValue("query")
	if query == "" {
		http.Error(w, "missing query", http.StatusBadRequest)
		return
	}
	if s.absent(query) {
		s.writeVector(w, nil, nil)
		return
	}
	switch r.URL.Path {
	case "/api/v1/query":
		s.instant(w, r, query)
	case "/api/v1/query_range":
		s.queryRange(w, r, query)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) absent(query string) bool {
	for _, metric := range s.Scenario.AbsentMetrics {
		if metric != "" && strings.Contains(query, metric) {
			return true
		}
	}
	return false
}

func (s *Server) instant(w http.ResponseWriter, r *http.Request, query string) {
	at := parseTime(r.FormValue("time"), time.Now())
	res, err := s.Fixture.Query(context.Background(), query, at)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	samples := res.Samples
	var warnings []string
	if s.Scenario.Partial {
		samples = dropEverySecond(samples)
		warnings = append(warnings, "partial response: store unavailable")
	}
	s.writeVector(w, samples, warnings)
}

func (s *Server) queryRange(w http.ResponseWriter, r *http.Request, query string) {
	start := parseTime(r.FormValue("start"), time.Time{})
	end := parseTime(r.FormValue("end"), start)
	step, err := parseStep(r.FormValue("step"))
	if err != nil || start.IsZero() || end.Before(start) {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}

	matrices, warnings, err := s.rangeSeries(query, start, end, step)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if s.Scenario.Partial {
		matrices = dropEverySecondMatrix(matrices)
		warnings = append(warnings, "partial response: store unavailable")
	}
	s.writeMatrix(w, matrices, warnings)
}

// rangeSeries prefers a range fixture entry and otherwise expands the instant
// fixture into a two-point matrix per series.
func (s *Server) rangeSeries(query string, start, end time.Time, step time.Duration) ([]thanos.Matrix, []string, error) {
	rr, rangeErr := s.Fixture.QueryRange(context.Background(), query, start, end, step)
	if rangeErr == nil {
		s.applyRangeScenario(rr.Series, start)
		return rr.Series, rr.Warnings, nil
	}
	// A fixture entry may hold an instant vector; expand it into a range.
	res, err := s.Fixture.Query(context.Background(), query, end)
	if err != nil {
		return nil, nil, rangeErr
	}
	matrices := make([]thanos.Matrix, 0, len(res.Samples))
	for _, sample := range res.Samples {
		matrices = append(matrices, thanos.Matrix{
			Labels: sample.Labels,
			Points: []thanos.Sample{
				{Labels: sample.Labels, Value: sample.Value, Timestamp: start},
				{Labels: sample.Labels, Value: sample.Value, Timestamp: end},
			},
		})
	}
	s.applyRangeScenario(matrices, start)
	return matrices, res.Warnings, nil
}

func (s *Server) applyRangeScenario(matrices []thanos.Matrix, start time.Time) {
	for i := range matrices {
		for j := range matrices[i].Points {
			if s.Scenario.RepeatTimestamps {
				matrices[i].Points[j].Timestamp = start
			}
			if s.Scenario.Skew != 0 && i > 0 {
				matrices[i].Points[j].Timestamp = matrices[i].Points[j].Timestamp.Add(s.Scenario.Skew)
			}
		}
	}
}

func (s *Server) writeVector(w http.ResponseWriter, samples []thanos.Sample, warnings []string) {
	result := make([]map[string]any, 0, len(samples))
	for _, sample := range samples {
		result = append(result, map[string]any{
			"metric": sample.Labels,
			"value":  []any{float64(sample.Timestamp.UnixMilli()) / 1000, strconv.FormatFloat(sample.Value, 'g', -1, 64)},
		})
	}
	s.write(w, "vector", result, warnings)
}

func (s *Server) writeMatrix(w http.ResponseWriter, matrices []thanos.Matrix, warnings []string) {
	result := make([]map[string]any, 0, len(matrices))
	for _, matrix := range matrices {
		values := make([][]any, 0, len(matrix.Points))
		for _, point := range matrix.Points {
			values = append(values, []any{float64(point.Timestamp.UnixMilli()) / 1000, strconv.FormatFloat(point.Value, 'g', -1, 64)})
		}
		result = append(result, map[string]any{"metric": matrix.Labels, "values": values})
	}
	s.write(w, "matrix", result, warnings)
}

func (s *Server) write(w http.ResponseWriter, resultType string, result any, warnings []string) {
	body := map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": resultType, "result": result},
	}
	if len(warnings) > 0 {
		body["warnings"] = warnings
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func parseTime(value string, fallback time.Time) time.Time {
	if value == "" {
		return fallback
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(seconds) {
		return fallback
	}
	return time.UnixMilli(int64(seconds * 1000)).UTC()
}

func parseStep(value string) (time.Duration, error) {
	if value == "" {
		return 0, errors.New("missing step")
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil || seconds <= 0 {
		return 0, fmt.Errorf("invalid step %q", value)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func dropEverySecond(samples []thanos.Sample) []thanos.Sample {
	if len(samples) < 2 {
		return samples
	}
	out := samples[:0]
	for i, sample := range samples {
		if i%2 == 0 {
			out = append(out, sample)
		}
	}
	return out
}

func dropEverySecondMatrix(matrices []thanos.Matrix) []thanos.Matrix {
	if len(matrices) < 2 {
		return matrices
	}
	out := matrices[:0]
	for i, matrix := range matrices {
		if i%2 == 0 {
			out = append(out, matrix)
		}
	}
	return out
}
