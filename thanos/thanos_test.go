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
