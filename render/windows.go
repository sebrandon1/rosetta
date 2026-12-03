package render

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/scope"
)

// rateFunctions are the PromQL functions whose range selector must span at
// least two collection intervals to produce a meaningful result.
var rateFunctions = []string{"rate", "irate", "increase", "delta"}

// WindowFinding is a range selector inside a rate-like function that is
// shorter than twice the collection interval.
type WindowFinding struct {
	Function string
	Window   time.Duration
	Minimum  time.Duration
}

// CheckRateWindows scans a rendered PromQL expression for range selectors
// inside rate, irate, increase and delta, and reports each one shorter than
// twice interval. A non-positive interval means DefaultForwardInterval.
func CheckRateWindows(query string, interval time.Duration) []WindowFinding {
	if interval <= 0 {
		interval = DefaultForwardInterval
	}
	minimum := 2 * interval
	var findings []WindowFinding
	for i := 0; i < len(query); i++ {
		fn := rateFunctionAt(query, i)
		if fn == "" {
			continue
		}
		spec, ok := rangeWindow(query, i+len(fn))
		if !ok {
			continue
		}
		window, err := parseWindow(spec)
		if err != nil {
			continue
		}
		if window < minimum {
			findings = append(findings, WindowFinding{
				Function: fn,
				Window:   window,
				Minimum:  minimum,
			})
		}
	}
	return findings
}

// MappingWindowFindings pairs a mapping with the short windows found in it.
type MappingWindowFindings struct {
	DefinitionID string
	Name         string
	Class        string
	Findings     []WindowFinding
}

// CheckCatalogRateWindows renders every runnable mapping and returns only the
// mappings whose rate windows are too short. Unrenderable mappings are skipped
// because they cannot be evaluated either.
func CheckCatalogRateWindows(c *catalog.Catalog, opts Options) []MappingWindowFindings {
	// The cluster name only satisfies the scope guard; window length does not
	// depend on which cluster a mapping is rendered for.
	cluster := scope.Cluster{Name: "check"}
	var out []MappingWindowFindings
	for _, m := range c.Mappings {
		query, err := Render(m, cluster, opts)
		if err != nil {
			continue
		}
		findings := CheckRateWindows(query, opts.Interval())
		if len(findings) == 0 {
			continue
		}
		out = append(out, MappingWindowFindings{
			DefinitionID: m.DefinitionID,
			Name:         m.Name,
			Class:        m.Class,
			Findings:     findings,
		})
	}
	return out
}

// rateFunctionAt returns the rate-like function starting at i, if any.
func rateFunctionAt(query string, i int) string {
	if i > 0 && isIdentChar(query[i-1]) {
		return ""
	}
	for _, fn := range rateFunctions {
		if strings.HasPrefix(query[i:], fn+"(") {
			return fn
		}
	}
	return ""
}

func isIdentChar(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// rangeWindow returns the selector of the first range at the top level of the
// call whose opening parenthesis is at open. A subquery step after a colon is
// dropped.
func rangeWindow(query string, open int) (string, bool) {
	depth := 0
	for i := open; i < len(query); i++ {
		switch query[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return "", false
			}
		case '[':
			if depth != 1 {
				continue
			}
			end := strings.IndexByte(query[i+1:], ']')
			if end < 0 {
				return "", false
			}
			spec := query[i+1 : i+1+end]
			if colon := strings.IndexByte(spec, ':'); colon >= 0 {
				spec = spec[:colon]
			}
			return spec, true
		}
	}
	return "", false
}

// parseWindow parses a PromQL duration such as 30s, 5m, 1h30m or 500ms.
func parseWindow(spec string) (time.Duration, error) {
	if spec == "" {
		return 0, fmt.Errorf("empty duration")
	}
	var total time.Duration
	for i := 0; i < len(spec); {
		start := i
		for i < len(spec) && spec[i] >= '0' && spec[i] <= '9' {
			i++
		}
		if start == i {
			return 0, fmt.Errorf("invalid duration %q", spec)
		}
		n, err := strconv.ParseInt(spec[start:i], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", spec, err)
		}
		var unit time.Duration
		switch {
		case strings.HasPrefix(spec[i:], "ms"):
			unit, i = time.Millisecond, i+2
		case strings.HasPrefix(spec[i:], "s"):
			unit, i = time.Second, i+1
		case strings.HasPrefix(spec[i:], "m"):
			unit, i = time.Minute, i+1
		case strings.HasPrefix(spec[i:], "h"):
			unit, i = time.Hour, i+1
		case strings.HasPrefix(spec[i:], "d"):
			unit, i = 24*time.Hour, i+1
		case strings.HasPrefix(spec[i:], "w"):
			unit, i = 7*24*time.Hour, i+1
		case strings.HasPrefix(spec[i:], "y"):
			unit, i = 365*24*time.Hour, i+1
		default:
			return 0, fmt.Errorf("invalid duration unit in %q", spec)
		}
		total += time.Duration(n) * unit
	}
	return total, nil
}
