package thanosmock

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/spoof"
	"github.com/sebrandon1/rosetta/thanos"
)

const vectorBody = `{"status":"success","data":{"resultType":"vector","result":[
 {"metric":{"cluster":"spoke-1","node":"n0"},"value":[1796072400,"1.5"]},
 {"metric":{"cluster":"spoke-1","node":"n1"},"value":[1796072400,"2.5"]}]}}`

func testFixture(t *testing.T) thanos.Fixture {
	t.Helper()
	return thanos.Fixture{"q": json.RawMessage(vectorBody)}
}

func testClient(t *testing.T, sc Scenario) *thanos.Client {
	t.Helper()
	s := New(testFixture(t), sc)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return thanos.NewClient(srv.URL, "", httpx.Options{Timeout: 5 * time.Second})
}

func TestInstant(t *testing.T) {
	client := testClient(t, Scenario{})
	res, err := client.Query(context.Background(), "q", time.Unix(1796072400, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 2 || res.Samples[0].Value != 1.5 || res.Samples[1].Value != 2.5 {
		t.Fatalf("samples = %+v", res.Samples)
	}
}

func TestAbsentMetric(t *testing.T) {
	client := testClient(t, Scenario{AbsentMetrics: []string{"q"}})
	res, err := client.Query(context.Background(), "q", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 0 {
		t.Errorf("samples = %d, want 0", len(res.Samples))
	}
}

func TestPartial(t *testing.T) {
	client := testClient(t, Scenario{Partial: true})
	res, err := client.Query(context.Background(), "q", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 1 {
		t.Errorf("samples = %d, want 1", len(res.Samples))
	}
	if len(res.Warnings) != 1 {
		t.Errorf("warnings = %v, want one", res.Warnings)
	}
}

func TestRangeFromInstantFixture(t *testing.T) {
	client := testClient(t, Scenario{})
	start := time.Unix(1796072400, 0)
	end := start.Add(2 * time.Minute)
	res, err := client.QueryRange(context.Background(), "q", start, end, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Series) != 2 || len(res.Series[0].Points) != 2 {
		t.Fatalf("series = %d, points = %d", len(res.Series), len(res.Series[0].Points))
	}
	if !res.Series[0].Points[0].Timestamp.Equal(start) || !res.Series[0].Points[1].Timestamp.Equal(end) {
		t.Errorf("timestamps = %v, %v", res.Series[0].Points[0].Timestamp, res.Series[0].Points[1].Timestamp)
	}
}

func TestRangeRepeatTimestamps(t *testing.T) {
	client := testClient(t, Scenario{RepeatTimestamps: true})
	start := time.Unix(1796072400, 0)
	res, err := client.QueryRange(context.Background(), "q", start, start.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range res.Series[0].Points {
		if !point.Timestamp.Equal(start) {
			t.Errorf("timestamp = %v, want %v", point.Timestamp, start)
		}
	}
}

func TestRangeSkew(t *testing.T) {
	client := testClient(t, Scenario{Skew: 10 * time.Minute})
	start := time.Unix(1796072400, 0)
	res, err := client.QueryRange(context.Background(), "q", start, start.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Series[0].Points[0].Timestamp.Equal(start) {
		t.Errorf("first series shifted: %v", res.Series[0].Points[0].Timestamp)
	}
	if got := res.Series[1].Points[0].Timestamp; !got.Equal(start.Add(10 * time.Minute)) {
		t.Errorf("second series = %v, want %v", got, start.Add(10*time.Minute))
	}
}

func TestBadRequests(t *testing.T) {
	s := New(testFixture(t), Scenario{})
	for _, r := range []string{
		"/api/v1/query",
		"/api/v1/query_range?query=q&start=1&end=0&step=60",
		"/api/v1/query_range?query=q&start=1&end=2&step=abc",
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("GET", r, nil))
		if rec.Code != 400 {
			t.Errorf("%s: status = %d, want 400", r, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/query?query=q&time=abc", nil))
	if rec.Code != 200 {
		t.Errorf("invalid time: status = %d, want 200 fallback", rec.Code)
	}
}

// TestTier0ThroughServer reproduces the Tier-0 evaluation over HTTP and checks
// it matches the in-process fixture replay.
func TestTier0ThroughServer(t *testing.T) {
	fx, err := thanos.LoadFixture("../testdata/spoke-1.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	tier0, err := c.Tier0()
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(tier0))
	for i, m := range tier0 {
		ids[i] = m.DefinitionID
	}
	cluster := scope.Cluster{Name: "spoke-1"}
	req := rosetta.Request{JobID: "job", DefinitionIDs: ids, Clusters: []scope.Cluster{cluster}, At: time.Unix(1796072497, 0)}

	inProcess := &rosetta.Engine{Catalog: c, Querier: fx, Resolver: spoof.Resolver{}}
	want, err := inProcess.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(New(fx, Scenario{}))
	defer srv.Close()
	overHTTP := &rosetta.Engine{
		Catalog: c, Resolver: spoof.Resolver{},
		Querier: thanos.NewClient(srv.URL, "", httpx.Options{Timeout: 5 * time.Second}),
	}
	got, err := overHTTP.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("HTTP result differs from the fixture replay:\n got %+v\nwant %+v", got, want)
	}
}
