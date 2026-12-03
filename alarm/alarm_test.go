package alarm

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/validate"
)

func TestDefinitionsCoverEveryCode(t *testing.T) {
	files := []struct {
		path   string
		prefix string
	}{
		{"../rosetta.go", "Code"},
		{"../validate/validate.go", "Diag"},
	}
	total := 0
	for _, f := range files {
		codes := stringConsts(t, f.path, f.prefix)
		if len(codes) == 0 {
			t.Fatalf("%s: no %s constants found", f.path, f.prefix)
		}
		for _, code := range codes {
			total++
			if _, ok := Definitions[rosetta.Code(code)]; !ok {
				t.Errorf("%s has no alarm definition", code)
			}
		}
	}
	if total < 18 {
		t.Errorf("found %d codes, want at least 18", total)
	}
}

func TestPayloads(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	p, ok := FromCode(rosetta.CodeDataUnavailable, at)
	if !ok {
		t.Fatal("DATA_UNAVAILABLE has no payload")
	}
	if p.Action != ActionRaise || p.Severity != SeverityMinor {
		t.Errorf("payload = %+v, want RAISE/MINOR", p)
	}

	p, ok = FromCode(rosetta.CodeDisabled, at)
	if !ok || p.Action != ActionClear {
		t.Errorf("DISABLED payload = %+v, ok = %v; want CLEAR", p, ok)
	}

	if _, ok := FromCode(rosetta.Code("NOT_A_CODE"), at); ok {
		t.Error("unknown code produced a payload")
	}

	out := rosetta.Outcome{
		Rejections:  []rosetta.Rejection{{Code: rosetta.CodeQueryFailed, DefinitionID: "d", Cluster: "c", Detail: "boom"}},
		Diagnostics: []rosetta.Diagnostic{{Code: rosetta.Code(validate.DiagOutOfRange), DefinitionID: "d", Cluster: "c", Detail: "range"}},
	}
	payloads := FromOutcome(out, at)
	if len(payloads) != 2 {
		t.Fatalf("payloads = %d, want 2", len(payloads))
	}
	if payloads[0].DefinitionID != "d" || payloads[0].Cluster != "c" || payloads[0].Detail != "boom" {
		t.Errorf("payload[0] = %+v", payloads[0])
	}
	if _, err := json.Marshal(payloads[0]); err != nil {
		t.Errorf("marshal: %v", err)
	}
}

// stringConsts returns the string values of constants whose name starts with
// prefix, parsed from the file's const declarations.
func stringConsts(t *testing.T, path, prefix string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, prefix) || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				out = append(out, value)
			}
		}
	}
	return out
}
