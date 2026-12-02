package rosetta

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/render"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

const reportingDoc = "docs/reporting-semantics.md"

// exampleTS is the sample time of every series in the reporting examples.
const exampleTS = 1796072400

// reportingExample is one engine run whose Outcome is shown in the reporting doc.
type reportingExample struct {
	name   string // marker in the doc: <!-- example:name -->
	class  string
	metric string
	series []exampleSeries
}

type exampleSeries struct {
	labels map[string]string
	value  string
}

var reportingExamples = []reportingExample{
	{
		name: "record", class: catalog.ClassNodeCluster, metric: "clusterCpuCapacityCores",
		series: []exampleSeries{{map[string]string{"cluster": "spoke-1"}, "16"}},
	},
	{
		name: "dimensions", class: catalog.ClassKubernetesNode, metric: "diskIoUtilization",
		series: []exampleSeries{
			{map[string]string{"cluster": "spoke-1", "instance": "worker-0", "device": "sda"}, "0.12"},
			{map[string]string{"cluster": "spoke-1", "instance": "worker-0", "device": "nvme0n1"}, "0.57"},
		},
	},
	{
		name: "data-unavailable", class: catalog.ClassNodeCluster, metric: "clusterCpuUtilization",
	},
	{
		// The same series forwarded through two Prometheus replicas that
		// disagree: forwarding labels are dropped, so the two collide.
		name: "ambiguous-series", class: catalog.ClassNodeCluster, metric: "clusterCpuUtilization",
		series: []exampleSeries{
			{map[string]string{"cluster": "spoke-1", "prometheus": "openshift-monitoring/k8s-0"}, "0.41"},
			{map[string]string{"cluster": "spoke-1", "prometheus": "openshift-monitoring/k8s-1"}, "0.43"},
		},
	},
	{
		// worker-9 is not in the inventory, so its series is dropped and noted
		// while worker-0 still produces a record.
		name: "unresolved-identity", class: catalog.ClassKubernetesNode, metric: "memoryTotalBytes",
		series: []exampleSeries{
			{map[string]string{"cluster": "spoke-1", "instance": "worker-0"}, "17179869184"},
			{map[string]string{"cluster": "spoke-1", "instance": "worker-9"}, "17179869184"},
		},
	},
}

// exampleResolver knows the spoke-1 cluster and its worker-0 node only.
var exampleResolver = project.StaticResolver{
	project.Key(catalog.ClassNodeCluster, "spoke-1"):                {ID: "cluster-spoke-1", TypeID: "type-node-cluster"},
	project.Key(catalog.ClassKubernetesNode, "spoke-1", "worker-0"): {ID: "node-worker-0", TypeID: "type-k8s-node"},
}

// run evaluates the example and returns its Outcome as indented JSON.
func (ex reportingExample) run(t *testing.T, c *catalog.Catalog) string {
	t.Helper()
	m, ok := c.ByName(ex.class, ex.metric)
	if !ok {
		t.Fatalf("no mapping %s/%s", ex.class, ex.metric)
	}
	opts := render.Options{SourceBindings: render.LegacyCollectorBindings()}
	q, err := render.Render(m, scope.Cluster{Name: "spoke-1"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	result := make([]any, 0, len(ex.series))
	for _, s := range ex.series {
		result = append(result, map[string]any{"metric": s.labels, "value": []any{exampleTS, s.value}})
	}
	body, err := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Catalog: c, Querier: thanos.Fixture{q: body}, Resolver: exampleResolver, Render: opts}
	req := request(m.DefinitionID)
	var outcome Outcome
	for o, err := range eng.EvaluateStream(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		outcome = o
	}
	out, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// exampleBlock matches one generated JSON block in the reporting doc.
var exampleBlock = regexp.MustCompile("(?s)(<!-- example:([a-z-]+) -->\n```json\n)(.*?)(\n```\n<!-- /example -->)")

// TestReportingDocExamples keeps the example JSON in docs/reporting-semantics.md
// in sync with what the engine produces. Run go test -update to rewrite it.
func TestReportingDocExamples(t *testing.T) {
	c := defaultCatalog(t)
	want := map[string]string{}
	for _, ex := range reportingExamples {
		want[ex.name] = ex.run(t, c)
	}

	doc, err := os.ReadFile(reportingDoc)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	updated := exampleBlock.ReplaceAllStringFunc(string(doc), func(block string) string {
		m := exampleBlock.FindStringSubmatch(block)
		name := m[2]
		seen[name] = true
		got, ok := want[name]
		if !ok {
			t.Errorf("%s: block %q has no example generator", reportingDoc, name)
			return block
		}
		if m[3] != got && !*update {
			t.Errorf("%s: example %q is stale; run go test -update and review the diff", reportingDoc, name)
		}
		return m[1] + got + m[4]
	})
	for name := range want {
		if !seen[name] {
			t.Errorf("%s: no <!-- example:%s --> block", reportingDoc, name)
		}
	}
	if *update && updated != string(doc) {
		if err := os.WriteFile(reportingDoc, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestReportingDocCoversEveryCode fails when a rejection or diagnostic code is
// added without a row in the reporting doc's outcome tables.
func TestReportingDocCoversEveryCode(t *testing.T) {
	doc, err := os.ReadFile(reportingDoc)
	if err != nil {
		t.Fatal(err)
	}
	codes := stringConsts(t, "rosetta.go", "Code")
	codes = append(codes, stringConsts(t, "validate/validate.go", "")...)
	if len(codes) < 12 {
		t.Fatalf("found only %d codes; is the parser still matching the const blocks?", len(codes))
	}
	for _, code := range codes {
		if !strings.Contains(string(doc), fmt.Sprintf("| `%s` |", code)) {
			t.Errorf("%s has no table row for %s", reportingDoc, code)
		}
	}
}

// stringConsts returns the values of the string constants in file. With
// typeName set, only constants declared with that type are returned; with it
// empty, only those whose name starts with "Diag".
func stringConsts(t *testing.T, file, typeName string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if typeName != "" {
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != typeName {
					continue
				}
			} else if !strings.HasPrefix(vs.Names[0].Name, "Diag") {
				continue
			}
			for _, v := range vs.Values {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, s)
				}
			}
		}
	}
	return out
}
