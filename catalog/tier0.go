package catalog

import "fmt"

// Tier0Names are the performance measures of the Tier-0 golden set from the
// O2IMS Performance API proposal, section 9.6. The same names also exist as
// PhysicalServer measures built on node metrics; Tier0Classes picks the two
// classes the set is defined over.
var Tier0Names = []string{
	"cpuUtilization", "numCpu", "load1PerCpu", "memoryUtilization", "memoryAvailableBytes",
	"memoryTotalBytes", "filesystemUtilization", "filesystemAvailBytes", "networkReceiveThroughput",
	"networkTransmitThroughput", "networkReceiveDrops", "networkTransmitDrops", "majorPageFaults",
	"diskIoUtilization", "clusterCpuUtilization", "clusterCpuUsageCores", "clusterCpuCapacityCores",
	"clusterMemoryUtilization", "clusterMemoryUsageBytes", "clusterMemoryCapacityBytes",
}

// Tier0Classes lists, in lookup order, the classes the Tier-0 names belong to.
var Tier0Classes = []string{ClassKubernetesNode, ClassNodeCluster}

// Tier0 returns the Tier-0 mappings in Tier0Names order. Each name is looked
// up in Tier0Classes order, so a name present in both classes resolves to the
// first one.
func (c *Catalog) Tier0() ([]*Mapping, error) {
	out := make([]*Mapping, 0, len(Tier0Names))
	for _, name := range Tier0Names {
		m, ok := c.tier0Lookup(name)
		if !ok {
			return nil, fmt.Errorf("tier-0 measure %q not in any of %v", name, Tier0Classes)
		}
		out = append(out, m)
	}
	return out, nil
}

// tier0Lookup finds a Tier-0 name in the first class that has it.
func (c *Catalog) tier0Lookup(name string) (*Mapping, bool) {
	for _, class := range Tier0Classes {
		if m, ok := c.ByName(class, name); ok {
			return m, true
		}
	}
	return nil, false
}
