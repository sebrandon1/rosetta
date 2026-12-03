// Command check-catalog prints the catalog quality report and exits non-zero
// when any finding is an error. It is meant for CI; warnings do not fail.
package main

import (
	"fmt"
	"os"

	"github.com/sebrandon1/rosetta/catalog"
)

func main() {
	c, err := catalog.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	r := catalog.Check(c)
	fmt.Printf("definitions=%d publishable=%d findings=%d\n", r.Definitions, r.Publishable, len(r.Findings))
	for _, f := range r.Findings {
		fmt.Printf("%-7s %-30s %s/%s %s\n", f.Severity, f.Code, f.Class, f.Name, f.Detail)
	}
	if r.HasErrors() {
		os.Exit(1)
	}
}
