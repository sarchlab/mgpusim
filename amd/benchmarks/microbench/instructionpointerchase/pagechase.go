package instructionpointerchase

import (
	_ "embed"
	"fmt"
	"slices"
)

const (
	DefaultCodeRegions    = 1
	DefaultRegionSpacing  = 4096
	pageChaseTargetBlocks = 64
)

var pageRegionCounts = []int{1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64}

//go:embed instruction_page_chase.hsaco
var pageChaseCodeObject []byte

// CheckPageParameters accepts the fixed-size layouts compiled for the page sweep.
func CheckPageParameters(regions, spacing, passes int) error {
	if !slices.Contains(pageRegionCounts, regions) {
		return fmt.Errorf("unsupported code region count %d; expected one of %v", regions, pageRegionCounts)
	}
	if spacing != 4096 && spacing != 65536 {
		return fmt.Errorf("unsupported code region spacing %d; expected 4096 or 65536 B", spacing)
	}
	return checkPasses(passes)
}

func pageKernelName(regions, spacing int) string {
	return fmt.Sprintf("instruction_page_chase_%d_%d", regions, spacing)
}
