// Package catalog loads the O2IMS Prometheus mapping catalog and its performance
// measure definitions, as published in openshift-kni/oran-o2ims#5313.
package catalog

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
)

// SourceCommit is the oran-o2ims#5313 head commit the embedded catalog was copied from.
const SourceCommit = "c5069f27de17a694aaece5dbbbc5ce56cc245cd6"

// Measure object classes used by the catalog.
const (
	ClassNodeCluster    = "NodeCluster"
	ClassKubernetesNode = "KubernetesNode"
	ClassPhysicalServer = "PhysicalServer"
)

// NodeIdentityLabels are the identity labels that name a node within a
// cluster: node-exporter series use "instance", kube-state-metrics use "node".
var NodeIdentityLabels = []string{"instance", "node"}

// PhysicalServerIdentityLabel names a physical server in hardware series. Its
// value has the form "<namespace>~<BareMetalHost name>", which is not the OS
// hostname.
const PhysicalServerIdentityLabel = "node_name"

// NodeLabel returns the mapping's node identity label, or "" for
// cluster-level mappings.
func (m *Mapping) NodeLabel() string {
	for _, l := range NodeIdentityLabels {
		if slices.Contains(m.IdentityLabels, l) {
			return l
		}
	}
	return ""
}

// DimensionModePreserveAll keeps every non-excluded, non-identity label as a dimension.
const DimensionModePreserveAll = "PRESERVE_ALL_REMAINING_LABELS"

//go:embed data/*.json
var embedded embed.FS

var definitionFiles = []string{"cluster-resource.json", "node-cluster.json", "physical-server.json"}

// Mapping is one entry of prometheus-mappings.json. Only the fields the
// translator acts on are typed; the rest stay in the source file.
type Mapping struct {
	DefinitionID             string                  `json:"performanceMeasureDefinitionId"`
	Name                     string                  `json:"measurementName"`
	Class                    string                  `json:"measureObjectClass"`
	SourceChannel            string                  `json:"sourceChannel"`
	SourceMetrics            []string                `json:"sourceMetrics"`
	PromQL                   string                  `json:"promql"`
	IdentityLabels           []string                `json:"resourceIdentityLabels"`
	DimensionLabels          []string                `json:"measurementDimensionLabels"`
	DimensionPolicy          *DimensionPolicy        `json:"measurementDimensionPolicy,omitempty"`
	FixedMatchers            map[string]string       `json:"fixedMatchers,omitempty"`
	SourceScopeRequirement   *SourceScopeRequirement `json:"sourceScopeRequirement,omitempty"`
	QueryScopeRequirement    string                  `json:"queryScopeRequirement,omitempty"`
	RecordingRuleRequirement json.RawMessage         `json:"recordingRuleRequirement,omitempty"`
	MeasurementRole          string                  `json:"measurementRole,omitempty"`

	// Fields below are set by overrides, never by the source catalog.

	// SumBy, when set, wraps the rendered query in sum by (SumBy...).
	SumBy []string `json:"-"`
	// Disabled, when non-empty, is the reason the mapping must not be evaluated.
	Disabled string `json:"-"`
}

// DimensionPolicy says how labels beyond the identity become dimensions.
type DimensionPolicy struct {
	Mode          string   `json:"mode"`
	ExcludeLabels []string `json:"excludeLabels"`
}

// SourceScopeRequirement says the mapping needs verified source matchers for a channel.
type SourceScopeRequirement struct {
	Channel string `json:"channel"`
}

// StandardsValidation records how far a measure dictionary has been validated.
type StandardsValidation struct {
	WG10DictionarySchema string `json:"wg10DictionarySchema"`
	CollectionMethods    string `json:"collectionMethods"`
	Publishable          bool   `json:"publishable"`
}

// MeasureDictionary is the document-level metadata of one definition file.
type MeasureDictionary struct {
	Class                   string              `json:"measureObjectClass"`
	ID                      string              `json:"performanceDictionaryId"`
	Format                  string              `json:"format"`
	Status                  string              `json:"status"`
	StandardsValidation     StandardsValidation `json:"standardsValidation"`
	InventoryResourceTypeID *string             `json:"inventoryResourceTypeId"`
}

// Definition is one O-RAN performance measure definition. Status and
// StandardsValidation are copied from the definition file that contains it.
type Definition struct {
	ID                  string              `json:"performanceMeasureDefinitionId"`
	Name                string              `json:"measurementName"`
	Class               string              `json:"measureObjectClass"`
	Description         string              `json:"description"`
	CollectionMethod    *string             `json:"collectionMethod"`
	Unit                *string             `json:"measurementUnit"`
	Status              string              `json:"-"`
	StandardsValidation StandardsValidation `json:"-"`
}

// CollectionMethodOrEmpty returns the collection method, or "" when the
// definition declares none.
func (d Definition) CollectionMethodOrEmpty() string {
	if d.CollectionMethod == nil {
		return ""
	}
	return *d.CollectionMethod
}

// UnitOrEmpty returns the unit, or "" when the definition has none.
func (d Definition) UnitOrEmpty() string {
	if d.Unit == nil {
		return ""
	}
	return *d.Unit
}

// Catalog is the loaded mapping catalog, indexed for lookup.
type Catalog struct {
	Mappings     []*Mapping
	Definitions  map[string]Definition
	Dictionaries []MeasureDictionary

	byID   map[string]*Mapping
	byName map[[2]string]*Mapping
}

// Load reads the embedded catalog copied from oran-o2ims#5313.
func Load() (*Catalog, error) {
	sub, err := fs.Sub(embedded, "data")
	if err != nil {
		return nil, fmt.Errorf("open embedded catalog: %w", err)
	}
	return LoadFS(sub)
}

// LoadFS reads prometheus-mappings.json and the three definition files from fsys.
func LoadFS(fsys fs.FS) (*Catalog, error) {
	var mf struct {
		Mappings []*Mapping `json:"mappings"`
	}
	if err := readJSON(fsys, "prometheus-mappings.json", &mf); err != nil {
		return nil, err
	}
	c := &Catalog{
		Mappings:    mf.Mappings,
		Definitions: map[string]Definition{},
		byID:        map[string]*Mapping{},
		byName:      map[[2]string]*Mapping{},
	}
	for _, f := range definitionFiles {
		var df struct {
			MeasureDictionary
			Definitions []Definition `json:"performanceMeasureDefinitions"`
		}
		if err := readJSON(fsys, f, &df); err != nil {
			return nil, err
		}
		c.Dictionaries = append(c.Dictionaries, df.MeasureDictionary)
		for _, d := range df.Definitions {
			d.Status = df.Status
			d.StandardsValidation = df.StandardsValidation
			c.Definitions[d.ID] = d
		}
	}
	for _, m := range c.Mappings {
		if _, dup := c.byID[m.DefinitionID]; dup {
			return nil, fmt.Errorf("duplicate mapping for definition %s", m.DefinitionID)
		}
		if _, ok := c.Definitions[m.DefinitionID]; !ok {
			return nil, fmt.Errorf("mapping %s/%s has no definition %s", m.Class, m.Name, m.DefinitionID)
		}
		c.byID[m.DefinitionID] = m
		c.byName[[2]string{m.Class, m.Name}] = m
	}
	return c, nil
}

// ByID returns the mapping for a performance measure definition ID.
func (c *Catalog) ByID(id string) (*Mapping, bool) {
	m, ok := c.byID[id]
	return m, ok
}

// ByName returns the mapping for a measure object class and measurement name.
func (c *Catalog) ByName(class, name string) (*Mapping, bool) {
	m, ok := c.byName[[2]string{class, name}]
	return m, ok
}

// Unit returns the measurement unit of the mapping's definition, or "".
func (c *Catalog) Unit(m *Mapping) string {
	return c.Definitions[m.DefinitionID].UnitOrEmpty()
}

func readJSON(fsys fs.FS, name string, v any) error {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	return nil
}
