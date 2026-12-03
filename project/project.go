// Package project maps validated series onto O2IMS resources and emits
// O-RAN PerformanceMeasurementRecords (O-Cloud IM 4.2.1.4.15).
package project

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/validate"
)

// Resource is an O2IMS inventory resource.
type Resource struct {
	ID     string
	TypeID string
}

// Resolver maps a series identity to an inventory resource.
//
// Identity always carries the cluster *name* (the "cluster" label), and
// implementations look the cluster up by name in the inventory. When the
// series carried ACM's "clusterID" label, Identity also has a "clusterID"
// key. It is only a cross-check: series computed by hub rules don't have it,
// so it must never be required.
//
// For class PhysicalServer, an implementation must follow the
// ClusterResource -> Resource hosting edge and return ok=false unless the
// relationship is confirmed one-to-one.
type Resolver interface {
	Resolve(ctx context.Context, class string, identity map[string]string) (r Resource, ok bool, err error)
}

// Record is a PerformanceMeasurementRecord. MeasurementDimensions is a
// rosetta extension carrying the series dimensions (e.g. device, mountpoint),
// which the IM record has no field for.
type Record struct {
	PerformanceMeasurementJobID        string    `json:"performanceMeasurementJobId,omitempty"`
	ResourceID                         string    `json:"resourceId"`
	ResourceTypeID                     string    `json:"resourceTypeId,omitempty"`
	PerformanceMeasurementDefinitionID string    `json:"performanceMeasurementDefinitionId"`
	TimeStamp                          time.Time `json:"timeStamp"`
	// SourceSampleTime is when the source actually sampled the value. TimeStamp
	// stays the collection time.
	SourceSampleTime      *time.Time        `json:"sourceSampleTime,omitempty"`
	MeasurementValue      float64           `json:"measurementValue"`
	IsSuspect             bool              `json:"isSuspect"`
	MeasurementDimensions map[string]string `json:"measurementDimensions,omitempty"`
}

// Unresolved is a series whose identity matched no inventory resource. Per
// resultHandling.unresolvedResourceIdentity it is omitted and recorded.
type Unresolved struct {
	Identity map[string]string
}

// Project resolves each series and builds records for mapping m.
func Project(ctx context.Context, r Resolver, jobID string, m *catalog.Mapping, series []validate.Series) ([]Record, []Unresolved, error) {
	var recs []Record
	var unresolved []Unresolved
	for _, s := range series {
		id := resolveIdentity(s)
		res, ok, err := r.Resolve(ctx, m.Class, id)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve %s %v: %w", m.Class, id, err)
		}
		if !ok {
			unresolved = append(unresolved, Unresolved{Identity: id})
			continue
		}
		var dims map[string]string
		if len(s.Dimensions) > 0 || s.ReportedUnit != "" {
			dims = make(map[string]string, len(s.Dimensions)+1)
			maps.Copy(dims, s.Dimensions)
		}
		if s.ReportedUnit != "" {
			dims["unit"] = s.ReportedUnit
		}
		recs = append(recs, Record{
			PerformanceMeasurementJobID:        jobID,
			ResourceID:                         res.ID,
			ResourceTypeID:                     res.TypeID,
			PerformanceMeasurementDefinitionID: m.DefinitionID,
			TimeStamp:                          s.Timestamp,
			SourceSampleTime:                   s.SourceSampleTime,
			MeasurementValue:                   s.Value,
			IsSuspect:                          s.Suspect,
			MeasurementDimensions:              dims,
		})
	}
	return recs, unresolved, nil
}

// resolveIdentity is the identity passed to the resolver: the series identity
// plus its clusterID, when it has one.
func resolveIdentity(s validate.Series) map[string]string {
	if s.ClusterID == "" {
		return s.Identity
	}
	id := maps.Clone(s.Identity)
	id[validate.ClusterIDLabel] = s.ClusterID
	return id
}

// StaticResolver is an in-memory Resolver keyed by class and identity
// labels, for tests and demos.
type StaticResolver map[string]Resource

// Key builds a StaticResolver key, e.g. Key("KubernetesNode", "spoke-1", "n1").
func Key(class string, parts ...string) string {
	k := class
	for _, p := range parts {
		k += "/" + p
	}
	return k
}

// Resolve implements Resolver using IdentityPath.
func (s StaticResolver) Resolve(_ context.Context, class string, id map[string]string) (Resource, bool, error) {
	r, ok := s[Key(class, IdentityPath(id)...)]
	return r, ok, nil
}

// IdentityPath returns the cluster name followed by the node name, when the
// identity has one.
func IdentityPath(id map[string]string) []string {
	parts := []string{id["cluster"]}
	for _, l := range catalog.NodeIdentityLabels {
		if v, ok := id[l]; ok {
			parts = append(parts, v)
		}
	}
	if v, ok := id[catalog.PhysicalServerIdentityLabel]; ok {
		parts = append(parts, v)
	}
	return parts
}
