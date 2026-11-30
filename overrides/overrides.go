// Package overrides applies rosetta's reviewed changes on top of the vendored
// oran-o2ims#5313 catalog. Every change lives in overrides.json with a reason
// and the lab evidence behind it, so the deviations stay visible and reviewable.
package overrides

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sebrandon1/rosetta/catalog"
)

//go:embed overrides.json
var defaultJSON []byte

// Override changes one mapping. Exactly one of SumBy or Disable must be set.
type Override struct {
	Class    string   `json:"class"`
	Name     string   `json:"name"`
	SumBy    []string `json:"sumBy,omitempty"`
	Disable  string   `json:"disable,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Evidence string   `json:"evidence"`
}

// Default returns the overrides embedded from overrides.json.
func Default() ([]Override, error) {
	return Parse(defaultJSON)
}

// Parse decodes and validates an overrides document.
func Parse(b []byte) ([]Override, error) {
	var doc struct {
		Overrides []Override `json:"overrides"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("parse overrides: %w", err)
	}
	for _, o := range doc.Overrides {
		if err := o.validate(); err != nil {
			return nil, err
		}
	}
	return doc.Overrides, nil
}

func (o Override) validate() error {
	id := o.Class + "/" + o.Name
	switch {
	case o.Class == "" || o.Name == "":
		return errors.New("override needs class and name")
	case (len(o.SumBy) > 0) == (o.Disable != ""):
		return fmt.Errorf("override %s: set exactly one of sumBy or disable", id)
	case o.Evidence == "":
		return fmt.Errorf("override %s: evidence is required", id)
	case len(o.SumBy) > 0 && o.Reason == "":
		return fmt.Errorf("override %s: reason is required for sumBy", id)
	}
	return nil
}

// Apply changes the catalog in place. It fails if an override names a
// mapping the catalog doesn't have, so stale overrides are caught when the
// catalog is refreshed.
func Apply(c *catalog.Catalog, overrides []Override) error {
	for _, o := range overrides {
		if err := o.validate(); err != nil {
			return err
		}
		m, ok := c.ByName(o.Class, o.Name)
		if !ok {
			return fmt.Errorf("override %s/%s: no such mapping in catalog", o.Class, o.Name)
		}
		if len(o.SumBy) > 0 {
			for _, l := range o.SumBy {
				if !contains(m.IdentityLabels, l) {
					return fmt.Errorf("override %s/%s: sumBy label %q is not an identity label", o.Class, o.Name, l)
				}
			}
			m.SumBy = append([]string(nil), o.SumBy...)
		}
		if o.Disable != "" {
			m.Disabled = o.Disable
		}
	}
	return nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
