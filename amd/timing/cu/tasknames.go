package cu

import "github.com/sarchlab/mgpusim/v5/amd/insts"

// taskNames are the full names of the places in a compute unit where its tasks
// happen. Every instruction passes several of them, observed or not, so they
// are built once.
type taskNames struct {
	units          unitNames
	wavefrontPool  string
	fetcher        string
	prefetcher     string
	scalarIssue    string
	coalesce       string
	vectorInFlight string
}

func makeTaskNames(owner string) taskNames {
	return taskNames{
		units:          makeUnitNames(owner),
		wavefrontPool:  owner + ".WFPool",
		fetcher:        owner + ".InstFetcher",
		prefetcher:     owner + ".InstPrefetcher",
		scalarIssue:    owner + ".smem_issue",
		coalesce:       owner + ".coalesce",
		vectorInFlight: owner + ".vmem-inflight-reg",
	}
}

// unitNames holds the name of each execution unit under one owner.
type unitNames [insts.ExeUnitSpecial + 1]string

func makeUnitNames(owner string) unitNames {
	var names unitNames
	for unit := range names {
		names[unit] = owner + "." + execUnitToString(insts.ExeUnit(unit))
	}
	return names
}

// InstTaskDetail is the Detail of an "inst" task. It holds IDs, not the
// execution objects, which the compute unit may replace while the task is open.
type InstTaskDetail struct {
	Wavefront   uint64
	Instruction uint64
	Format      string
}
