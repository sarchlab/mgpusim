package cuissue

import (
	"strconv"
	"strings"
)

// status reproduces the native host oracle for lane zero of one wave.
func (p Parameters) status(g geometry, group, wave int) uint32 {
	switch p.Family {
	case VMem:
		return 0
	case Grid:
		if p.Program == "empty" {
			return sentinel
		}
		i := uint32(group*g.block + wave*64 + g.rounds*4*g.block)
		return i ^ (i << 2) ^ (i ^ 0x5a5a5a5a)
	default:
		return p.loopStatus(g.rounds, uint32(wave*64))
	}
}

func (p Parameters) loopStatus(rounds int, id uint32) uint32 {
	if p.Program == "loop_only" {
		return 4 * id
	}
	if p.Program == "compare_branch" {
		return 4*id + uint32((rounds+1)/2)
	}
	variant, count, _ := strings.Cut(p.Program, "_k")
	k, _ := strconv.Atoi(count)
	independent := strings.HasSuffix(variant, "_independent")
	address := strings.HasPrefix(variant, "address_")
	a := [4]uint32{id, id, id, id}
	var branches uint32
	for rem := rounds; rem > 0; rem-- {
		for j := range k {
			chain := 0
			if independent {
				chain = j % len(a)
			}
			if address {
				a[chain] = ((a[chain] + 1) << 2) ^ id
			} else {
				a[chain] += 4
			}
		}
		if address {
			branches += uint32(rem & 1)
		}
	}
	return a[0] + a[1] + a[2] + a[3] + branches
}
