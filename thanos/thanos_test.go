package thanos

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/go-toolbox/retry"
)

const okBody = `{"status":"success","warnings":["w1"],"data":{"resultType":"vector","result":[
 {"metric":{"cluster":"spoke-1"},"value":[1796072497.43,"0.25"]},
 {"metric":{"cluster":"spoke-2"},"value":[1796072497.43,"NaN"]}]}}`

func TestParse(t *testing.T) {
	r, err := Parse([]byte(okBody))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Samples) != 2 || r.Samples[0].Value != 0.25 || r.Samples[0].Labels["cluster"] != "spoke-1" {
		t.Fatalf("unexpected samples %+v", r.Samples)
	}
	if !math.IsNaN(r.Samples[1].Value) {
		t.Error("NaN not preserved")
	}
	if want := time.UnixMilli(1796072497430).UTC(); !r.Samples[0].Timestamp.Equal(want) {
		t.Errorf("timestamp = %v, want %v", r.Samples[0].Timestamp, want)
	}
	if len(r.Warnings) != 1 {
		t.Errorf("warnings = %v", r.Warnings)
	}
}

func TestParseErrors(t *testing.T) {
	for name, body := range map[string]string{
		"error status":  `{"status":"error","errorType":"bad_data","error":"parse error"}`,
		"matrix":        `{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		"bad value":     `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"x"]}]}}`,
		"bad json":      `{`,
		"bad timestamp": `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":["x","1"]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(body)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestClientQuery(t *testing.T) {
	var gotMethod, gotQuery, gotPartial, gotRes, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		gotMethod, gotQuery, gotPartial, gotRes = r.Method, q.Get("query"), q.Get("partial_response"), q.Get("max_source_resolution")
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/prefix/", HTTP: srv.Client(), Token: "t0k"}
	r, err := c.Query(context.Background(), `up{cluster="a"}`, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Samples) != 2 {
		t.Fatalf("samples = %d", len(r.Samples))
	}
	if gotMethod != http.MethodGet || gotQuery != `up{cluster="a"}` || gotPartial != "false" || gotRes != "0s" || gotAuth != "Bearer t0k" {
		t.Errorf("request: method=%s query=%q partial=%q res=%q auth=%q", gotMethod, gotQuery, gotPartial, gotRes, gotAuth)
	}
}

func TestClientQueryRetriesTransientFailure(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "", httpx.Options{})
	c.Retry = []retry.HTTPOption{retry.WithBaseDelay(time.Millisecond)}
	if _, err := c.Query(context.Background(), "up", time.Now()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestClientQueryErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		maxBytes int64
		check    func(error) bool
	}{
		{"prometheus error body", http.StatusBadRequest, `{"status":"error","errorType":"bad_data","error":"nope"}`,
			0, func(err error) bool { return errors.Is(err, ErrQuery) }},
		{"unauthorized", http.StatusUnauthorized, "denied", 0, httpx.IsAuthError},
		{"oversized body", http.StatusOK, strings.Repeat("x", 64), 32, func(err error) bool { return err != nil && !errors.Is(err, ErrQuery) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, MaxResponseBytes: tc.maxBytes}
			_, err := c.Query(context.Background(), "x", time.Now())
			if !tc.check(err) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestClientQueryCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&Client{BaseURL: "http://127.0.0.1:1"}).Query(ctx, "x", time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// countingTransport counts attempts and answers with the given error.
type countingTransport struct {
	attempts *int
	err      error
}

func (t countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	*t.attempts++
	return nil, t.err
}

// A certificate the client does not trust, or a name that does not resolve,
// must fail on the first attempt instead of costing three.
func TestClientQueryDoesNotRetryPermanentTransportErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"untrusted certificate", x509.UnknownAuthorityError{}},
		{"dns not found", &net.DNSError{Err: "no such host", Name: "nope.invalid", IsNotFound: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts int
			c := &Client{
				BaseURL: "https://example.invalid",
				HTTP:    &http.Client{Transport: countingTransport{attempts: &attempts, err: tc.err}},
				Retry:   []retry.HTTPOption{retry.WithBaseDelay(time.Millisecond)},
			}
			if _, err := c.Query(context.Background(), "up", time.Now()); err == nil {
				t.Fatal("expected an error")
			}
			if attempts != 1 {
				t.Errorf("attempts = %d, want 1", attempts)
			}
		})
	}
}

// A transient transport error must still be retried.
func TestClientQueryRetriesTransientTransportErrors(t *testing.T) {
	var attempts int
	c := &Client{
		BaseURL: "https://example.invalid",
		HTTP:    &http.Client{Transport: countingTransport{attempts: &attempts, err: io.ErrUnexpectedEOF}},
		Retry:   []retry.HTTPOption{retry.WithBaseDelay(time.Millisecond)},
	}
	if _, err := c.Query(context.Background(), "up", time.Now()); err == nil {
		t.Fatal("expected an error")
	}
	if attempts != retry.DefaultMaxAttempts {
		t.Errorf("attempts = %d, want %d", attempts, retry.DefaultMaxAttempts)
	}
}

func TestLoadFixture(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(good, []byte(`{"up":`+okBody+`}`), 0o600)
	_ = os.WriteFile(bad, []byte(`{`), 0o600)
	if f, err := LoadFixture(good); err != nil || len(f) != 1 {
		t.Fatalf("good fixture: %v %v", f, err)
	}
	for _, p := range []string{bad, filepath.Join(dir, "missing.json")} {
		if _, err := LoadFixture(p); err == nil {
			t.Errorf("%s: expected error", p)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Fixture{}).Query(ctx, "up", time.Time{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled fixture query: %v", err)
	}
}

func TestFixture(t *testing.T) {
	f := Fixture{"up": []byte(okBody)}
	if _, err := f.Query(context.Background(), "up", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Query(context.Background(), "down", time.Time{}); !errors.Is(err, ErrNoFixture) {
		t.Fatalf("err = %v, want ErrNoFixture", err)
	}
}

const matrixBody = `{"status":"success","warnings":["w"],"data":{"resultType":"matrix","result":[
 {"metric":{"cluster":"spoke-1"},"values":[[1796072400,"0.5"],[1796072460,"1"]]},
 {"metric":{"cluster":"spoke-2"},"values":[]}]}}`

func TestParseRange(t *testing.T) {
	rr, err := ParseRange([]byte(matrixBody))
	if err != nil {
		t.Fatal(err)
	}
	m, warnings := rr.Series, rr.Warnings
	if len(m) != 2 || len(m[0].Points) != 2 || m[0].Points[1].Value != 1 {
		t.Fatalf("matrix = %+v", m)
	}
	if m[0].Labels["cluster"] != "spoke-1" {
		t.Errorf("labels = %v", m[0].Labels)
	}
	if len(warnings) != 1 || warnings[0] != "w" {
		t.Errorf("warnings = %v", warnings)
	}
	if want := time.UnixMilli(1796072400000).UTC(); !m[0].Points[0].Timestamp.Equal(want) {
		t.Errorf("timestamp = %v, want %v", m[0].Points[0].Timestamp, want)
	}
}

func TestParseRangeErrors(t *testing.T) {
	for name, body := range map[string]string{
		"vector":    `{"status":"success","data":{"resultType":"vector","result":[]}}`,
		"error":     `{"status":"error","errorType":"bad_data","error":"nope"}`,
		"bad json":  `{`,
		"bad pair":  `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[["x","1"]]}]}}`,
		"bad value": `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1,2]]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseRange([]byte(body)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestClientQueryRange(t *testing.T) {
	var gotPath, gotStart, gotEnd, gotStep, gotPartial, gotTime string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		q := r.URL.Query()
		gotStart, gotEnd, gotStep = q.Get("start"), q.Get("end"), q.Get("step")
		gotPartial, gotTime = q.Get("partial_response"), q.Get("time")
		_, _ = w.Write([]byte(matrixBody))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "", httpx.Options{})
	start := time.Unix(100, 0)
	end := time.Unix(160, 0)
	rr, err := c.QueryRange(context.Background(), "up", start, end, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rr.Series) != 2 {
		t.Fatalf("series = %d", len(rr.Series))
	}
	if len(rr.Warnings) != 1 || rr.Warnings[0] != "w" {
		t.Errorf("warnings = %v, want [w]", rr.Warnings)
	}
	if gotPath != "/api/v1/query_range" {
		t.Errorf("path = %s", gotPath)
	}
	if gotStart != "100.000" || gotEnd != "160.000" || gotStep != "15.000" {
		t.Errorf("start/end/step = %s/%s/%s", gotStart, gotEnd, gotStep)
	}
	if gotPartial != "false" || gotTime != "" {
		t.Errorf("partial=%s time=%s", gotPartial, gotTime)
	}
}

func TestFixtureQueryRange(t *testing.T) {
	f := Fixture{"up": []byte(matrixBody)}
	rr, err := f.QueryRange(context.Background(), "up", time.Time{}, time.Time{}, time.Minute)
	if err != nil || len(rr.Series) != 2 {
		t.Fatalf("rr = %+v err = %v", rr, err)
	}
	if len(rr.Warnings) != 1 || rr.Warnings[0] != "w" {
		t.Errorf("warnings = %v, want [w]", rr.Warnings)
	}
	if _, err := f.QueryRange(context.Background(), "down", time.Time{}, time.Time{}, time.Minute); !errors.Is(err, ErrNoFixture) {
		t.Errorf("err = %v, want ErrNoFixture", err)
	}
}

func TestFixtureQueryRangeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Fixture{"up": []byte(matrixBody)}).QueryRange(ctx, "up", time.Time{}, time.Time{}, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// A range query that fails at the HTTP layer surfaces the error, just as an
// instant query does.
func TestClientQueryRangeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"nope"}`))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL}
	if _, err := c.QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Second); !errors.Is(err, ErrQuery) {
		t.Fatalf("err = %v, want ErrQuery", err)
	}
}

func TestClientRejectsBadURL(t *testing.T) {
	c := &Client{BaseURL: "http://[::1"}
	if _, err := c.Query(context.Background(), "up", time.Now()); err == nil {
		t.Fatal("expected an error for an unparseable base URL")
	}
}

// writeBodyFor answers an instant query with okBody and a range query with
// matrixBody.
func writeBodyFor(w http.ResponseWriter, r *http.Request) {
	body := okBody
	if strings.HasSuffix(r.URL.Path, "query_range") {
		body = matrixBody
	}
	_, _ = w.Write([]byte(body))
}

// A zero-value Client sends exactly the request it always has: raw data and
// no partial responses.
func TestClientZeroValueRequestUnchanged(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		writeBodyFor(w, r)
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Query(context.Background(), "up", time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.QueryRange(context.Background(), "up", time.Unix(100, 0), time.Unix(160, 0), 15*time.Second); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/api/v1/query?max_source_resolution=0s&partial_response=false&query=up&time=100.000",
		"/api/v1/query_range?end=160.000&max_source_resolution=0s&partial_response=false&query=up&start=100.000&step=15.000",
	}
	if len(got) != len(want) {
		t.Fatalf("requests = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// Both endpoints send the configured resolution and partial-response setting.
func TestClientResolutionParams(t *testing.T) {
	var gotRes, gotPartial string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotRes, gotPartial = q.Get("max_source_resolution"), q.Get("partial_response")
		writeBodyFor(w, r)
	}))
	defer srv.Close()

	calls := map[string]func(*Client) error{
		"query": func(c *Client) error {
			_, err := c.Query(context.Background(), "up", time.Unix(100, 0))
			return err
		},
		"query_range": func(c *Client) error {
			_, err := c.QueryRange(context.Background(), "up", time.Unix(100, 0), time.Unix(160, 0), time.Minute)
			return err
		},
	}
	for endpoint, call := range calls {
		for _, tc := range []struct{ res, wantRes string }{
			{"", "0s"}, {"0s", "0s"}, {"auto", "auto"}, {"5m", "5m"}, {"1h", "1h"},
		} {
			for _, partial := range []bool{false, true} {
				gotRes, gotPartial = "", ""
				c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), MaxSourceResolution: tc.res, AllowPartialResponse: partial}
				if err := call(c); err != nil {
					t.Fatalf("%s res=%q partial=%v: %v", endpoint, tc.res, partial, err)
				}
				wantPartial := "false"
				if partial {
					wantPartial = "true"
				}
				if gotRes != tc.wantRes || gotPartial != wantPartial {
					t.Errorf("%s res=%q partial=%v: sent res=%q partial=%q", endpoint, tc.res, partial, gotRes, gotPartial)
				}
			}
		}
	}
}

// An invalid resolution fails before any request reaches the server.
func TestClientInvalidResolution(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()

	for _, res := range []string{"1d", "-5m", "fast", "AUTO"} {
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), MaxSourceResolution: res}
		if _, err := c.Query(context.Background(), "up", time.Unix(100, 0)); !errors.Is(err, ErrInvalidResolution) {
			t.Errorf("Query res=%q: err = %v, want ErrInvalidResolution", res, err)
		}
		if _, err := c.QueryRange(context.Background(), "up", time.Unix(100, 0), time.Unix(160, 0), time.Minute); !errors.Is(err, ErrInvalidResolution) {
			t.Errorf("QueryRange res=%q: err = %v, want ErrInvalidResolution", res, err)
		}
	}
	if requests != 0 {
		t.Errorf("server saw %d requests, want 0", requests)
	}
}

// A malformed range body is an error from the client and the fixture alike.
func TestQueryRangeDecodeError(t *testing.T) {
	bad := `{"status":"success","data":{"resultType":"vector","result":[]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(bad))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Second); !errors.Is(err, ErrQuery) {
		t.Errorf("client err = %v, want ErrQuery", err)
	}
	if _, err := (Fixture{"up": []byte(bad)}).QueryRange(context.Background(), "up", time.Time{}, time.Time{}, time.Minute); !errors.Is(err, ErrQuery) {
		t.Errorf("fixture err = %v, want ErrQuery", err)
	}
}
