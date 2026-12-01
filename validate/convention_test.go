package validate

import (
	"fmt"
	"testing"

	"github.com/sebrandon1/rosetta/thanos"
)

func TestNormalizeWithConventions(t *testing.T) {
	cases := []struct {
		name      string
		unit      string
		conv      Convention
		values    []float64
		wantValue []float64
		wantUnit  string
		wantDiag  string
	}{
		{
			name: "keep percent", unit: "percent", conv: ConventionKeep,
			values: []float64{42}, wantValue: []float64{42}, wantUnit: "",
		},
		{
			name: "percent to ratio", unit: "percent", conv: ConventionPercentToRatio,
			values: []float64{42, 100, 0}, wantValue: []float64{0.42, 1, 0}, wantUnit: "ratio",
			wantDiag: DiagUnitConverted,
		},
		{
			name: "percent already a ratio", unit: "percent", conv: ConventionPercentToRatio,
			values: []float64{0.42, 1}, wantValue: []float64{0.42, 1}, wantUnit: "ratio",
			wantDiag: DiagPercentAsRatio,
		},
		{
			name: "ratio to percent", unit: "ratio", conv: ConventionRatioToPercent,
			values: []float64{0.42, 1, 0}, wantValue: []float64{42, 100, 0}, wantUnit: "percent",
			wantDiag: DiagUnitConverted,
		},
		{
			name: "ratio untouched by percent convention", unit: "ratio", conv: ConventionPercentToRatio,
			values: []float64{0.5}, wantValue: []float64{0.5}, wantUnit: "",
		},
		{
			name: "bytes untouched", unit: "bytes", conv: ConventionRatioToPercent,
			values: []float64{1024}, wantValue: []float64{1024}, wantUnit: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			samples := make([]thanos.Sample, len(tc.values))
			for i, v := range tc.values {
				samples[i] = sample(v, "cluster", "c", "instance", fmt.Sprintf("n%d", i))
			}
			got, diags, err := NormalizeWith(nodeMapping, tc.unit, samples, Options{Convention: tc.conv})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.wantValue) {
				t.Fatalf("series = %d, want %d", len(got), len(tc.wantValue))
			}
			for i := range got {
				if i == 0 && got[i].Timestamp != t0 {
					t.Errorf("timestamp changed")
				}
				if got[i].Value != tc.wantValue[i] {
					t.Errorf("value[%d] = %g, want %g", i, got[i].Value, tc.wantValue[i])
				}
				if got[i].ReportedUnit != tc.wantUnit {
					t.Errorf("unit[%d] = %q, want %q", i, got[i].ReportedUnit, tc.wantUnit)
				}
			}
			if tc.wantDiag == "" {
				if len(diags) != 0 {
					t.Errorf("unexpected diagnostics %v", diags)
				}
				return
			}
			if codes(diags)[tc.wantDiag] != 1 {
				t.Errorf("diags = %v, want one %s", diags, tc.wantDiag)
			}
		})
	}
}

// Values converted from percent must be range-checked against the target unit,
// so 100% becomes 1.0 and is not flagged as out of range.
func TestConvertedValuesAreInRange(t *testing.T) {
	got, diags, err := NormalizeWith(nodeMapping, "percent",
		[]thanos.Sample{sample(100, "cluster", "c", "instance", "n1")},
		Options{Convention: ConventionPercentToRatio})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Value != 1 || got[0].Suspect {
		t.Errorf("value = %g suspect = %v, want 1 and not suspect", got[0].Value, got[0].Suspect)
	}
	if codes(diags)[DiagOutOfRange] != 0 {
		t.Errorf("diagnostics = %v, want no range failure", diags)
	}
}

// A ratio converted to percent keeps the out-of-range check meaningful.
func TestRatioToPercentStillChecksRange(t *testing.T) {
	got, diags, err := NormalizeWith(nodeMapping, "ratio",
		[]thanos.Sample{sample(2, "cluster", "c", "instance", "n1")},
		Options{Convention: ConventionRatioToPercent})
	if err != nil {
		t.Fatal(err)
	}
	// The value is converted first (2 -> 200) and then range-checked against
	// the target unit, where 200 is outside [0, 100].
	if !got[0].Suspect || codes(diags)[DiagOutOfRange] != 1 {
		t.Errorf("suspect = %v diags = %v", got[0].Suspect, diags)
	}
}
