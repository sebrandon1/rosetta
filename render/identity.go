package render

import (
	"slices"
	"strings"
)

// aggregationFunctions are the PromQL aggregators whose grouping can drop
// resource identity labels.
var aggregationFunctions = map[string]bool{
	"sum": true, "avg": true, "min": true, "max": true, "count": true,
	"group": true, "stddev": true, "stdvar": true, "topk": true,
	"bottomk": true, "quantile": true, "count_values": true,
}

// CheckIdentityAggregation returns the identity labels that the outermost
// aggregation of query drops. An expression whose outermost node is not a
// single aggregation call, including one with a binary operator around it,
// drops nothing measurable and returns nil.
func CheckIdentityAggregation(query string, identityLabels []string) []string {
	mode, grouped, ok := topAggregation(strings.TrimSpace(query))
	if !ok {
		return nil
	}
	switch mode {
	case "by":
		var dropped []string
		for _, label := range identityLabels {
			if !slices.Contains(grouped, label) {
				dropped = append(dropped, label)
			}
		}
		return dropped
	case "without":
		var dropped []string
		for _, label := range identityLabels {
			if slices.Contains(grouped, label) {
				dropped = append(dropped, label)
			}
		}
		return dropped
	default:
		return slices.Clone(identityLabels)
	}
}

// AggregateByIdentity wraps query in sum by (identityLabels) when its
// outermost aggregation drops an identity label. It is a no-op otherwise.
// The wrap makes the aggregation explicit; it cannot restore a label that the
// inner aggregation already removed.
func AggregateByIdentity(query string, identityLabels []string) string {
	if len(identityLabels) == 0 || len(CheckIdentityAggregation(query, identityLabels)) == 0 {
		return query
	}
	labels := slices.Clone(identityLabels)
	slices.Sort(labels)
	return "sum by (" + strings.Join(labels, ",") + ") (" + query + ")"
}

// topAggregation parses an expression that consists of exactly one
// aggregation call. Both PromQL grouping forms are accepted:
// "sum by (a) (expr)" and "sum(expr) by (a)".
func topAggregation(q string) (mode string, labels []string, ok bool) {
	i := 0
	for i < len(q) && isNameChar(q[i]) {
		i++
	}
	if !aggregationFunctions[q[:i]] {
		return "", nil, false
	}
	rest := strings.TrimLeft(q[i:], " \t\n")
	if strings.HasPrefix(rest, "(") {
		end := matchingParen(rest, 0)
		if end < 0 {
			return "", nil, false
		}
		tail := strings.TrimLeft(rest[end+1:], " \t\n")
		if tail == "" {
			return "all", nil, true
		}
		mode, labels, tail, ok = parseGrouping(tail)
		if !ok || tail != "" {
			return "", nil, false
		}
		return mode, labels, true
	}
	mode, labels, rest, ok = parseGrouping(rest)
	if !ok {
		return "", nil, false
	}
	end := matchingParen(rest, 0)
	if end < 0 || strings.TrimSpace(rest[end+1:]) != "" {
		return "", nil, false
	}
	return mode, labels, true
}

// parseGrouping parses "by (labels)" or "without (labels)" and returns what
// follows the closing parenthesis.
func parseGrouping(s string) (mode string, labels []string, rest string, ok bool) {
	switch {
	case hasKeyword(s, "by"):
		mode, s = "by", strings.TrimLeft(s[len("by"):], " \t\n")
	case hasKeyword(s, "without"):
		mode, s = "without", strings.TrimLeft(s[len("without"):], " \t\n")
	default:
		return "", nil, "", false
	}
	end := matchingParen(s, 0)
	if end < 0 {
		return "", nil, "", false
	}
	return mode, splitLabels(s[1:end]), strings.TrimLeft(s[end+1:], " \t\n"), true
}

func isNameChar(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func hasKeyword(s, keyword string) bool {
	return strings.HasPrefix(s, keyword) && len(s) > len(keyword) && isSpace(s[len(keyword)])
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// matchingParen returns the index of the parenthesis that closes the one at
// open, skipping parentheses inside quoted label values. It returns -1 when
// the expression is unbalanced.
func matchingParen(s string, open int) int {
	if open >= len(s) || s[open] != '(' {
		return -1
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' {
					i++
				}
				i++
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func splitLabels(s string) []string {
	parts := strings.Split(s, ",")
	labels := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
			p = p[1 : len(p)-1]
		}
		if p != "" {
			labels = append(labels, p)
		}
	}
	return labels
}
