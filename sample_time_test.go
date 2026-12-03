package rosetta

import (
	"context"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

type sampleQuerier struct {
	instant thanos.Result
	ranged  thanos.RangeResult
}

func (q *sampleQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return q.instant, nil
}

func (q *sampleQuerier) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (thanos.RangeResult, error) {
	return q.ranged, nil
}

func TestCaptureSourceSampleTime(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sampleAt := at.Add(-2 * time.Minute)
	eng, _, req := sampleEngine(t, at, sampleAt)
	eng.CaptureSourceSampleTime = true

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 {
		t.Fatalf("records = %d, want 1", len(res.Records))
	}
	rec := res.Records[0]
	if rec.SourceSampleTime == nil || !rec.SourceSampleTime.Equal(sampleAt) {
		t.Errorf("source sample time = %v, want %v", rec.SourceSampleTime, sampleAt)
	}
	if !rec.TimeStamp.Equal(at) {
		t.Errorf("collection time = %v, want %v", rec.TimeStamp, at)
	}
}

func TestSuppressDuplicateSamples(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sampleAt := at.Add(-time.Minute)
	eng, q, req := sampleEngine(t, at, sampleAt)
	eng.SuppressDuplicateSamples = true

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 {
		t.Fatalf("first tick records = %d, want 1", len(res.Records))
	}

	req.At = at.Add(5 * time.Minute)
	res, err = eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 0 {
		t.Errorf("second tick records = %d, want 0", len(res.Records))
	}
	if !diagnosticPresent(res.Diagnostics, CodeDuplicateSample) {
		t.Errorf("diagnostics = %+v, want %s", res.Diagnostics, CodeDuplicateSample)
	}

	next := sampleAt.Add(5 * time.Minute)
	q.ranged.Series[0].Points[0].Timestamp = next
	req.At = at.Add(10 * time.Minute)
	res, err = eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 || res.Records[0].SourceSampleTime == nil ||
		!res.Records[0].SourceSampleTime.Equal(next) {
		t.Errorf("third tick records = %+v, want one record at %v", res.Records, next)
	}
}

func TestSourceSampleTimeWithoutRangeSupport(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, _, req := sampleEngine(t, at, at)
	eng.Querier = stubQuerier{res: eng.Querier.(*sampleQuerier).instant}
	eng.CaptureSourceSampleTime = true

	res, err := eng.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 || res.Records[0].SourceSampleTime != nil {
		t.Errorf("records = %+v, want one record without a source sample time", res.Records)
	}
	if !diagnosticPresent(res.Diagnostics, CodeSampleTimeUnavailable) {
		t.Errorf("diagnostics = %+v, want %s", res.Diagnostics, CodeSampleTimeUnavailable)
	}
}

func TestSuppressKeepsRecordsWithoutSampleTime(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng, q, req := sampleEngine(t, at, at.Add(-time.Minute))
	eng.SuppressDuplicateSamples = true
	q.ranged.Series = nil

	for tick := 0; tick < 2; tick++ {
		req.At = at.Add(time.Duration(tick) * 5 * time.Minute)
		res, err := eng.Evaluate(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Records) != 1 || res.Records[0].SourceSampleTime != nil {
			t.Errorf("tick %d records = %+v, want one record without a sample time", tick, res.Records)
		}
	}
}

func TestRecordKeyIncludesDimensions(t *testing.T) {
	a := project.Record{ResourceID: "node-0", MeasurementDimensions: map[string]string{"device": "sda"}}
	b := project.Record{ResourceID: "node-0", MeasurementDimensions: map[string]string{"device": "sdb"}}
	if recordKey(a) == recordKey(b) {
		t.Error("records with different dimensions share a key")
	}
	if recordKey(a) != recordKey(project.Record{ResourceID: "node-0", MeasurementDimensions: map[string]string{"device": "sda"}}) {
		t.Error("record key is not deterministic")
	}
}

func TestIdentityKey(t *testing.T) {
	if got := identityKey(nil, map[string]string{"cluster": "c"}); got != "" {
		t.Errorf("no labels: got %q", got)
	}
	if got := identityKey([]string{"cluster", "node"}, map[string]string{"cluster": "c"}); got != "" {
		t.Errorf("missing label: got %q", got)
	}
	if got := identityKey([]string{"cluster", "node"}, map[string]string{"cluster": "c", "node": "n"}); got != "c\x00n" {
		t.Errorf("got %q", got)
	}
}

func sampleEngine(t *testing.T, at, sampleAt time.Time) (*Engine, *sampleQuerier, Request) {
	t.Helper()
	c := defaultCatalog(t)
	m, ok := c.ByName(catalog.ClassKubernetesNode, "cpuUtilization")
	if !ok {
		t.Fatal("cpuUtilization not found")
	}
	m.PromQL = `metric{${scope}}`
	m.IdentityLabels = []string{"cluster", "node"}
	m.SourceChannel = render.ChannelPlatformAllowlist
	m.SourceScopeRequirement = nil
	m.SumBy = nil

	labels := map[string]string{"cluster": "spoke-1", "node": "node-0"}
	q := &sampleQuerier{
		instant: thanos.Result{Samples: []thanos.Sample{{
			Labels: labels, Value: 42, Timestamp: at,
		}}},
		ranged: thanos.RangeResult{Series: []thanos.Matrix{
			{
				Labels: labels,
				Points: []thanos.Sample{{Labels: labels, Value: 42, Timestamp: sampleAt}},
			},
			{
				// A series without the node identity label is ignored.
				Labels: map[string]string{"cluster": "spoke-1"},
				Points: []thanos.Sample{{Timestamp: sampleAt}},
			},
		}},
	}
	eng := &Engine{
		Catalog:  c,
		Querier:  q,
		Resolver: project.StaticResolver{project.Key(catalog.ClassKubernetesNode, "spoke-1", "node-0"): {ID: "node-0", TypeID: "type-node"}},
		Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
	}
	req := Request{
		JobID:         "job-1",
		DefinitionIDs: []string{m.DefinitionID},
		Clusters:      []scope.Cluster{{Name: "spoke-1"}},
		At:            at,
	}
	return eng, q, req
}

func diagnosticPresent(diagnostics []Diagnostic, code Code) bool {
	for _, d := range diagnostics {
		if d.Code == code {
			return true
		}
	}
	return false
}
