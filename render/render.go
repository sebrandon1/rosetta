// Package render turns a catalog mapping and a cluster scope into an
// executable PromQL query, filling the template variables the catalog defines.
package render

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/scope"
)

// DefaultForwardInterval is ACM Observability's default metrics forwarding interval.
const DefaultForwardInterval = 5 * time.Minute

// minCounterWindow is the catalog's floor for counterWindow.
const minCounterWindow = 5 * time.Minute

var (
	// ErrUnsupported means the mapping needs a translation step this MVP doesn't implement.
	ErrUnsupported = errors.New("unsupported in this version")
	// ErrUnresolvedSourceBinding means the mapping needs verified source matchers
	// for its channel and none were supplied. Per the catalog, it must not run.
	ErrUnresolvedSourceBinding = errors.New("unresolved source binding")
	// ErrDisabled means an override disabled the mapping.
	ErrDisabled = errors.New("mapping disabled by override")
)

var leftover = regexp.MustCompile(`\$\{[A-Za-z]+\}`)

// SourceBinding is the verified set of source-label matchers for one channel
// on one cluster. An empty Matchers map means "verified: no extra matchers
// needed", which renders ${sourceScope} as empty.
type SourceBinding struct {
	Matchers map[string]string
}

// Options controls rendering.
type Options struct {
	// ForwardInterval is the effective ACM forwarding interval. Zero means DefaultForwardInterval.
	ForwardInterval time.Duration
	// SourceBindings maps a catalog sourceChannel to its verified binding.
	SourceBindings map[string]SourceBinding
	// AggregateByIdentity wraps the rendered expression in sum by the
	// mapping's identity labels when its outermost aggregation drops one.
	// Mappings with an explicit SumBy override are left alone.
	AggregateByIdentity bool
}

// Channel names used by the catalog's sourceScopeRequirement.channel.
const (
	// ChannelPlatformAllowlist is ACM's default platform metric allowlist.
	ChannelPlatformAllowlist = "metrics_list.yaml"
	// ChannelUserWorkload is the user-workload metric allowlist.
	ChannelUserWorkload = "uwl_metrics_list.yaml"
)

// LegacyCollectorBindings returns bindings for ACM's legacy metrics-collector,
// which forwards the default allowlist channel without a distinguishing label.
// This was verified on a live hub; series forwarded this way carry no channel label.
func LegacyCollectorBindings() map[string]SourceBinding {
	return map[string]SourceBinding{ChannelPlatformAllowlist: {}}
}

// MCOABindings returns bindings for both allowlist channels from matcher sets
// verified against the collector that forwards them: an empty SourceBinding
// means "verified: no extra matchers needed".
//
// Do not fabricate these. On a hub where the user-workload channel cannot be
// told apart from the platform channel (no channel label, and metrics shared
// between the two allowlists), pass only ChannelPlatformAllowlist through
// LegacyCollectorBindings instead; the user-workload mappings then stay
// refused, which is what the catalog's sourceBindingPolicy requires.
func MCOABindings(platform, userWorkload SourceBinding) map[string]SourceBinding {
	return map[string]SourceBinding{
		ChannelPlatformAllowlist: platform,
		ChannelUserWorkload:      userWorkload,
	}
}

// Interval returns the effective forwarding interval: ForwardInterval, or
// DefaultForwardInterval when it is not set.
func (o Options) Interval() time.Duration {
	if o.ForwardInterval <= 0 {
		return DefaultForwardInterval
	}
	return o.ForwardInterval
}

// CounterWindow returns max(5m, 3 * forwardInterval), the catalog's default.
func (o Options) CounterWindow() time.Duration {
	return max(minCounterWindow, 3*o.Interval())
}

// PresenceGuard returns a PromQL expression that is 1 at every step where q
// has at least one sample in the window. It lets a range read tell "the series
// is present but this step has no sample" from "the series is absent".
//
// A range selector only accepts a vector selector, so the subquery form is
// used and works for any expression.
func PresenceGuard(q string, window time.Duration) string {
	if window <= 0 {
		window = DefaultForwardInterval
	}
	return fmt.Sprintf("count_over_time((%s)[%s:]) > 0", q, Duration(window))
}

// Render returns the PromQL for mapping m scoped to cluster c.
func Render(m *catalog.Mapping, c scope.Cluster, opts Options) (string, error) {
	if m.Disabled != "" {
		return "", fmt.Errorf("%w: %s", ErrDisabled, m.Disabled)
	}
	if len(m.RecordingRuleRequirement) > 0 {
		return "", fmt.Errorf("%w: recording-rule provenance checks", ErrUnsupported)
	}
	if m.QueryScopeRequirement != "" {
		// Physical-server measures are scoped by resolving the server first and
		// matching its verified BareMetalHost identity; the cluster matcher is
		// enough here because validation keeps one series per node_name.
		if m.Class != catalog.ClassPhysicalServer || !strings.Contains(m.QueryScopeRequirement, "BareMetalHost") {
			return "", fmt.Errorf("%w: BMC/BareMetalHost identity matchers", ErrUnsupported)
		}
	}
	matchers, err := c.Matchers(m)
	if err != nil {
		return "", err
	}
	sourceScope := ""
	if req := m.SourceScopeRequirement; req != nil {
		b, ok := opts.SourceBindings[req.Channel]
		if !ok {
			return "", fmt.Errorf("%w: channel %s", ErrUnresolvedSourceBinding, req.Channel)
		}
		sourceScope = b.Selector()
	}
	q := strings.NewReplacer(
		"${scope}", matchers,
		"${sourceScope}", sourceScope,
		"${counterWindow}", Duration(opts.CounterWindow()),
	).Replace(m.PromQL)
	if v := leftover.FindString(q); v != "" {
		return "", fmt.Errorf("%w: template variable %s", ErrUnsupported, v)
	}
	if len(m.SumBy) > 0 {
		q = fmt.Sprintf("sum by (%s) (%s)", strings.Join(m.SumBy, ", "), q)
	} else if opts.AggregateByIdentity {
		q = AggregateByIdentity(q, m.IdentityLabels)
	}
	return q, nil
}

// Selector renders the binding's matchers as a suffix for a label selector:
// ",k1=\"v1\",k2=\"v2\"" in key order, or "" when no matchers are needed.
func (b SourceBinding) Selector() string {
	if len(b.Matchers) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, k := range slices.Sorted(maps.Keys(b.Matchers)) {
		fmt.Fprintf(&sb, ",%s=%s", k, scope.Quote(b.Matchers[k]))
	}
	return sb.String()
}

// Duration formats d as a PromQL duration, using the largest whole unit.
// Non-positive durations have no whole unit, so they render as milliseconds.
func Duration(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	case d >= time.Second && d%time.Second == 0:
		return fmt.Sprintf("%ds", d/time.Second)
	default:
		return fmt.Sprintf("%dms", d/time.Millisecond)
	}
}
