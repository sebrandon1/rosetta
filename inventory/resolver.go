package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sebrandon1/rosetta/catalog"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/validate"
)

// DefaultTTL is how long a Resolver reuses inventory lists.
const DefaultTTL = 60 * time.Second

// ErrAmbiguous means a name matched more than one inventory object, so the
// name join is unsafe for that identity.
var ErrAmbiguous = errors.New("ambiguous inventory match")

// Lister is the inventory API the Resolver reads. *Client implements it.
type Lister interface {
	NodeClusters(ctx context.Context) ([]NodeCluster, error)
	ClusterResources(ctx context.Context) ([]ClusterResource, error)
	ResourcePools(ctx context.Context) ([]ResourcePool, error)
	Resources(ctx context.Context, poolID string) ([]Resource, error)
}

// Resolver implements project.Resolver against the O2IMS inventory. It is
// safe for concurrent use.
//
//   - NodeCluster: the NodeCluster whose name equals the "cluster" label.
//   - KubernetesNode: within that NodeCluster's clusterResourceIds, the
//     ClusterResource whose name equals the "instance" label, or else the
//     "node" label.
//   - PhysicalServer: that ClusterResource's inventory Resource, only when
//     its resourceId is set and no other ClusterResource shares it.
//
// No match is ok=false. More than one match is an ErrAmbiguous error, because
// the join is on names. When the identity carries a clusterID that differs
// from the resolved nodeClusterId, the series is not resolved (ok=false) and
// the mismatch is counted in Stats.
//
// Lists are fetched in full and reused for TTL, so resolving N series costs
// O(1) requests, not O(N). PhysicalServer lists are fetched only when a
// PhysicalServer is resolved.
type Resolver struct {
	Lister Lister
	// TTL is how long lists are reused. Zero means DefaultTTL.
	TTL time.Duration
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	snap    *snapshot
	servers *serverIndex

	checked       atomic.Int64
	mismatched    atomic.Int64
	bmhResolved   atomic.Int64
	bmhUnresolved atomic.Int64
}

// Stats counts the clusterID cross-checks and BareMetalHost lookups since the
// Resolver was created.
type Stats struct {
	// ClusterIDChecked is the number of identities that carried a clusterID
	// and named a known cluster.
	ClusterIDChecked int64
	// ClusterIDMismatched is how many of those differed from nodeClusterId.
	ClusterIDMismatched int64
	// BareMetalHostResolved is the number of node_name identities that matched
	// exactly one inventory resource.
	BareMetalHostResolved int64
	// BareMetalHostUnresolved is the number that matched none or several.
	BareMetalHostUnresolved int64
}

// Stats returns the cross-check and BareMetalHost counts.
func (r *Resolver) Stats() Stats {
	return Stats{
		ClusterIDChecked:        r.checked.Load(),
		ClusterIDMismatched:     r.mismatched.Load(),
		BareMetalHostResolved:   r.bmhResolved.Load(),
		BareMetalHostUnresolved: r.bmhUnresolved.Load(),
	}
}

// snapshot is one fetch of the cluster API.
type snapshot struct {
	at        time.Time
	byName    map[string][]NodeCluster
	resources map[string]ClusterResource // by clusterResourceId
	// resourceUse counts ClusterResources per inventory resourceId.
	resourceUse map[string]int
}

// serverIndex is one fetch of the inventory API.
type serverIndex struct {
	at     time.Time
	byID   map[string]Resource
	byName map[string][]Resource
}

// Resolve implements project.Resolver.
func (r *Resolver) Resolve(ctx context.Context, class string, id map[string]string) (project.Resource, bool, error) {
	snap, err := r.clusters(ctx)
	if err != nil {
		return project.Resource{}, false, err
	}
	nc, ok, err := snap.cluster(id["cluster"])
	if !ok || err != nil {
		return project.Resource{}, false, err
	}
	if cid := id[validate.ClusterIDLabel]; cid != "" {
		r.checked.Add(1)
		if cid != nc.ID {
			r.mismatched.Add(1)
			return project.Resource{}, false, nil
		}
	}
	switch class {
	case catalog.ClassNodeCluster:
		return project.Resource{ID: nc.ID, TypeID: nc.TypeID}, true, nil
	case catalog.ClassPhysicalServer:
		if bmh := id[catalog.PhysicalServerIdentityLabel]; bmh != "" {
			return r.resolveBareMetalHost(ctx, bmh)
		}
	case catalog.ClassKubernetesNode:
	default:
		return project.Resource{}, false, nil
	}
	cr, ok, err := snap.node(nc, id)
	if !ok || err != nil {
		return project.Resource{}, false, err
	}
	if class == catalog.ClassKubernetesNode {
		return project.Resource{ID: cr.ID, TypeID: cr.TypeID}, true, nil
	}
	if cr.ResourceID == "" || cr.ResourceID == NilID || snap.resourceUse[cr.ResourceID] != 1 {
		return project.Resource{}, false, nil
	}
	servers, err := r.serverIndex(ctx)
	if err != nil {
		return project.Resource{}, false, err
	}
	res, ok := servers.byID[cr.ResourceID]
	return project.Resource{ID: res.ID, TypeID: res.TypeID}, ok, nil
}

// resolveBareMetalHost maps "<namespace>~<name>" to the one inventory resource
// with that BareMetalHost name.
func (r *Resolver) resolveBareMetalHost(ctx context.Context, identity string) (project.Resource, bool, error) {
	servers, err := r.serverIndex(ctx)
	if err != nil {
		return project.Resource{}, false, err
	}
	name := identity
	if i := strings.IndexByte(identity, '~'); i >= 0 {
		name = identity[i+1:]
	}
	matches := servers.byName[name]
	if len(matches) != 1 {
		r.bmhUnresolved.Add(1)
		return project.Resource{}, false, nil
	}
	r.bmhResolved.Add(1)
	return project.Resource{ID: matches[0].ID, TypeID: matches[0].TypeID}, true, nil
}

// cluster returns the one NodeCluster called name.
func (s *snapshot) cluster(name string) (NodeCluster, bool, error) {
	ncs := s.byName[name]
	switch {
	case name == "" || len(ncs) == 0:
		return NodeCluster{}, false, nil
	case len(ncs) > 1:
		ids := make([]string, len(ncs))
		for i, nc := range ncs {
			ids[i] = nc.ID
		}
		return NodeCluster{}, false, fmt.Errorf("%w: cluster name %q is used by NodeClusters %s", ErrAmbiguous, name, strings.Join(ids, ", "))
	}
	return ncs[0], true, nil
}

// node returns the one ClusterResource of nc named by the identity's node
// label: the first of catalog.NodeIdentityLabels that the identity has.
func (s *snapshot) node(nc NodeCluster, id map[string]string) (ClusterResource, bool, error) {
	var name string
	for _, l := range catalog.NodeIdentityLabels {
		if name = id[l]; name != "" {
			break
		}
	}
	if name == "" {
		return ClusterResource{}, false, nil
	}
	var matches []ClusterResource
	for _, crID := range nc.ClusterResourceIDs {
		if cr, ok := s.resources[crID]; ok && cr.Name == name {
			matches = append(matches, cr)
		}
	}
	switch len(matches) {
	case 0:
		return ClusterResource{}, false, nil
	case 1:
		return matches[0], true, nil
	}
	ids := make([]string, len(matches))
	for i, cr := range matches {
		ids[i] = cr.ID
	}
	return ClusterResource{}, false, fmt.Errorf("%w: node %q in cluster %q is used by ClusterResources %s", ErrAmbiguous, name, nc.Name, strings.Join(ids, ", "))
}

// clusters returns the cached cluster snapshot, refreshing it when stale.
// Callers wait for one refresh instead of each fetching.
func (r *Resolver) clusters(ctx context.Context) (*snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.snap != nil && now.Sub(r.snap.at) < r.ttl() {
		return r.snap, nil
	}
	ncs, err := r.Lister.NodeClusters(ctx)
	if err != nil {
		return nil, fmt.Errorf("inventory: list node clusters: %w", err)
	}
	crs, err := r.Lister.ClusterResources(ctx)
	if err != nil {
		return nil, fmt.Errorf("inventory: list cluster resources: %w", err)
	}
	s := &snapshot{
		at:          now,
		byName:      make(map[string][]NodeCluster, len(ncs)),
		resources:   make(map[string]ClusterResource, len(crs)),
		resourceUse: map[string]int{},
	}
	for _, nc := range ncs {
		s.byName[nc.Name] = append(s.byName[nc.Name], nc)
	}
	for _, cr := range crs {
		s.resources[cr.ID] = cr
		s.resourceUse[cr.ResourceID]++
	}
	r.snap = s
	return s, nil
}

// serverIndex returns the cached inventory resources, refreshing them when stale.
func (r *Resolver) serverIndex(ctx context.Context) (*serverIndex, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.servers != nil && now.Sub(r.servers.at) < r.ttl() {
		return r.servers, nil
	}
	pools, err := r.Lister.ResourcePools(ctx)
	if err != nil {
		return nil, fmt.Errorf("inventory: list resource pools: %w", err)
	}
	idx := &serverIndex{at: now, byID: map[string]Resource{}, byName: map[string][]Resource{}}
	for _, p := range pools {
		res, err := r.Lister.Resources(ctx, p.ID)
		if err != nil {
			return nil, fmt.Errorf("inventory: list resources of pool %s: %w", p.ID, err)
		}
		for _, x := range res {
			idx.byID[x.ID] = x
			if x.Name != "" {
				idx.byName[x.Name] = append(idx.byName[x.Name], x)
			}
		}
	}
	r.servers = idx
	return idx, nil
}

func (r *Resolver) ttl() time.Duration {
	if r.TTL <= 0 {
		return DefaultTTL
	}
	return r.TTL
}

func (r *Resolver) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

var _ project.Resolver = (*Resolver)(nil)
