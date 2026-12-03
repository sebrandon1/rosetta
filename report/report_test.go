package report

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta/project"
)

func TestJSONRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	env := New(Subscription{ID: "s-1", Consumer: "smo", DefinitionIDs: []string{"d-1"}}, "job-1", at, records(3))
	env.Dimensions = map[string]string{"site": "lab"}

	encoded, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Envelope
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, env) {
		t.Errorf("round trip changed the envelope:\n got %+v\nwant %+v", decoded, env)
	}

	frames := env.Frames(2)
	encoded, err = json.Marshal(frames)
	if err != nil {
		t.Fatal(err)
	}
	var decodedFrames []Frame
	if err := json.Unmarshal(encoded, &decodedFrames); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decodedFrames, frames) {
		t.Errorf("frame round trip changed the frames")
	}
}

func TestFrames(t *testing.T) {
	cases := []struct {
		name    string
		records int
		size    int
		want    int
	}{
		{"empty", 0, 2, 1},
		{"exact", 4, 2, 2},
		{"remainder", 5, 2, 3},
		{"all in one", 5, 0, 1},
		{"one per frame", 3, 1, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := Envelope{Records: records(tc.records)}
			frames := env.Frames(tc.size)
			if len(frames) != tc.want {
				t.Fatalf("frames = %d, want %d", len(frames), tc.want)
			}
			total := 0
			for i, f := range frames {
				if f.Sequence != i {
					t.Errorf("frame %d sequence = %d", i, f.Sequence)
				}
				if f.Last != (i == len(frames)-1) {
					t.Errorf("frame %d last = %v", i, f.Last)
				}
				total += len(f.Records)
			}
			if total != tc.records {
				t.Errorf("records paged = %d, want %d", total, tc.records)
			}
		})
	}
}

func TestApplyDimensions(t *testing.T) {
	env := Envelope{
		Dimensions: map[string]string{"site": "lab", "unit": "cores"},
		Records: []project.Record{
			{MeasurementDimensions: map[string]string{"unit": "percent"}},
			{},
		},
	}
	env.ApplyDimensions()
	if got := env.Records[0].MeasurementDimensions["unit"]; got != "percent" {
		t.Errorf("record overrode envelope dimension: %q", got)
	}
	if got := env.Records[0].MeasurementDimensions["site"]; got != "lab" {
		t.Errorf("site = %q, want lab", got)
	}
	if got := env.Records[1].MeasurementDimensions; got["site"] != "lab" || got["unit"] != "cores" {
		t.Errorf("missing dimensions = %v", got)
	}

	empty := Envelope{Records: []project.Record{{}}}
	empty.ApplyDimensions()
	if empty.Records[0].MeasurementDimensions != nil {
		t.Error("no envelope dimensions should leave records alone")
	}
}

func records(n int) []project.Record {
	out := make([]project.Record, n)
	for i := range out {
		out[i] = project.Record{ResourceID: "r", MeasurementValue: float64(i)}
	}
	return out
}
