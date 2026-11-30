package thanos

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
		"error status": `{"status":"error","errorType":"bad_data","error":"parse error"}`,
		"matrix":       `{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		"bad value":    `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"x"]}]}}`,
		"bad json":     `{`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(body)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestClientQuery(t *testing.T) {
	var gotQuery, gotPartial, gotRes, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		gotQuery, gotPartial, gotRes = r.Form.Get("query"), r.Form.Get("partial_response"), r.Form.Get("max_source_resolution")
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/", HTTP: srv.Client(), Token: "t0k"}
	r, err := c.Query(context.Background(), `up{cluster="a"}`, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Samples) != 2 {
		t.Fatalf("samples = %d", len(r.Samples))
	}
	if gotQuery != `up{cluster="a"}` || gotPartial != "false" || gotRes != "0s" || gotAuth != "Bearer t0k" {
		t.Errorf("request: query=%q partial=%q res=%q auth=%q", gotQuery, gotPartial, gotRes, gotAuth)
	}
}

func TestClientQueryHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"nope"}`))
	}))
	defer srv.Close()
	_, err := (&Client{BaseURL: srv.URL}).Query(context.Background(), "x", time.Now())
	if !errors.Is(err, ErrQuery) {
		t.Fatalf("err = %v, want ErrQuery", err)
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
