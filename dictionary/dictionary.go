// Package dictionary projects the catalog's performance measure definitions
// into the shape a performance dictionary consumer expects: one entry per
// definition, grouped by measure object class. The catalog is the only source
// of unit, description and dimension information, because the hub's Thanos
// returns no metric metadata.
package dictionary

import (
	"cmp"
	"slices"

	"github.com/sebrandon1/rosetta/catalog"
)

// Entry is one performance measure definition as it appears in the dictionary.
type Entry struct {
	DefinitionID    string   `json:"performanceMeasureDefinitionId"`
	Name            string   `json:"measurementName"`
	Class           string   `json:"measureObjectClass"`
	MeasurementType string   `json:"measurementType,omitempty"`
	Unit            string   `json:"measurementUnit,omitempty"`
	Description     string   `json:"description,omitempty"`
	Dimensions      []string `json:"measurementDimensionLabels,omitempty"`
	DimensionPolicy string   `json:"measurementDimensionPolicy,omitempty"`
	// MeasureSet is the definition's role in the measure set, such as
	// SOURCE_MEASUREMENT or CONTEXT_INDICATOR; empty when undeclared.
	MeasureSet  string `json:"measureSet,omitempty"`
	MappingName string `json:"mappingName,omitempty"`
}

// Class groups the dictionary entries of one measure object class.
type Class struct {
	Class   string  `json:"measureObjectClass"`
	Entries []Entry `json:"entries"`
}

// Dictionary is the deterministic projection of a catalog. Classes are sorted
// by class name and entries by definition ID. Unmapped lists the definitions
// that have no runnable mapping, so they are visible instead of silently
// dropped.
type Dictionary struct {
	Classes  []Class `json:"classes"`
	Unmapped []Entry `json:"unmappedDefinitions,omitempty"`
}

// Build projects c into a dictionary. It never fails: a definition without a
// mapping is reported in Unmapped.
func Build(c *catalog.Catalog) *Dictionary {
	byDefinition := make(map[string]*catalog.Mapping, len(c.Mappings))
	for _, m := range c.Mappings {
		byDefinition[m.DefinitionID] = m
	}

	d := &Dictionary{}
	entries := make(map[string][]Entry)
	for id, def := range c.Definitions {
		e := Entry{
			DefinitionID:    id,
			Name:            def.Name,
			Class:           def.Class,
			MeasurementType: def.CollectionMethodOrEmpty(),
			Unit:            def.UnitOrEmpty(),
			Description:     def.Description,
		}
		m, ok := byDefinition[id]
		if !ok {
			d.Unmapped = append(d.Unmapped, e)
			continue
		}
		e.MappingName = m.Name
		e.Dimensions = slices.Clone(m.DimensionLabels)
		if m.DimensionPolicy != nil {
			e.DimensionPolicy = m.DimensionPolicy.Mode
		}
		e.MeasureSet = m.MeasurementRole
		entries[e.Class] = append(entries[e.Class], e)
	}

	for class, list := range entries {
		slices.SortFunc(list, func(a, b Entry) int {
			return cmp.Compare(a.DefinitionID, b.DefinitionID)
		})
		d.Classes = append(d.Classes, Class{Class: class, Entries: list})
	}
	slices.SortFunc(d.Classes, func(a, b Class) int {
		return cmp.Compare(a.Class, b.Class)
	})
	slices.SortFunc(d.Unmapped, func(a, b Entry) int {
		if a.Class != b.Class {
			return cmp.Compare(a.Class, b.Class)
		}
		return cmp.Compare(a.DefinitionID, b.DefinitionID)
	})
	return d
}

// Len returns the number of mapped entries across every class.
func (d *Dictionary) Len() int {
	n := 0
	for _, c := range d.Classes {
		n += len(c.Entries)
	}
	return n
}
