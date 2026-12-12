package memorylevelbandwidth

import "testing"

func sweep(visit func(Parameters)) {
	for _, op := range []string{"read", "write"} {
		for _, policy := range []string{"default", "device_scope"} {
			for _, groups := range []int{1, 8, 32, 64, 96, 128, 160, 224, 304} {
				for _, mib := range []int{2, 4, 8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 320, 384, 512} {
					for _, burst := range []int{8, 32} {
						for _, passes := range []int{1, 2, 4} {
							visit(Parameters{op, policy, groups, mib, burst, passes})
						}
					}
				}
			}
		}
	}
}

func TestInvalidParameters(t *testing.T) {
	valid := Parameters{"read", "default", 8, 24, 8, 1}
	for _, p := range []Parameters{
		{"copy", "default", 8, 24, 8, 1}, {"read", "bypass_l1", 8, 24, 8, 1}, {"read", "default", 16, 24, 8, 1},
		{"read", "default", 8, 1, 8, 1}, {"read", "default", 8, 24, 16, 1}, {"read", "default", 8, 24, 8, 3},
	} {
		if p.Validate() == nil {
			t.Errorf("%+v was accepted", p)
		}
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
}

// One pass moves at least 128 MiB: ceil(128 MiB / working set) sweeps.
func TestSweepsPerPass(t *testing.T) {
	for mib, perPass := range map[int]int{2: 64, 24: 6, 48: 3, 96: 2, 128: 1, 512: 1} {
		for _, passes := range []int{1, 2, 4} {
			p := Parameters{"read", "default", 8, mib, 8, passes}
			if got := p.sweeps(); got != passes*perPass {
				t.Errorf("%d MiB, %d passes: %d sweeps, want %d", mib, passes, got, passes*perPass)
			}
		}
	}
}

func TestSymbols(t *testing.T) {
	p := Parameters{"write", "device_scope", 8, 24, 32, 1}
	if got := p.symbol(); got != "memory_level_bandwidth_write_k32_device_scope" {
		t.Fatalf("symbol %s", got)
	}
	sweep(func(p Parameters) {
		if _, err := kernels.ReadFile(p.symbol() + ".hsaco"); err != nil {
			t.Fatal(err)
		}
	})
}

// Every configuration of the sweep is valid, and its waves own contiguous,
// non-overlapping slab ranges that cover the working set exactly.
func TestPartitionCoversWorkingSet(t *testing.T) {
	sweep(func(p Parameters) {
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		next := 0
		for g := range p.waves() {
			start, count := p.waveRange(g)
			if start != next || count < 1 {
				t.Fatalf("%+v wave %d: range [%d, +%d) after slab %d", p, g, start, count, next)
			}
			next = start + count
		}
		if next != p.slabs() {
			t.Fatalf("%+v: waves cover %d of %d slabs", p, next, p.slabs())
		}
	})
}

// stepModel follows the kernel instruction by instruction: each wave issues
// sweeps × count instructions, advances one slab per instruction and wraps at its range end, and instruction k loads
// into destination slot k mod burst. The checksum sums every slot.
func stepModel(p Parameters, data []uint32, g, lane int) uint32 {
	start, count := p.waveRange(g)
	slots := make([][4]uint32, p.Burst)
	slab := start
	for k := range p.sweeps() * count {
		copy(slots[k%p.Burst][:], data[slab*slabWords+lane*4:])
		if slab++; slab == start+count {
			slab = start
		}
	}
	var sum uint32
	for _, slot := range slots {
		sum += slot[0] + slot[1] + slot[2] + slot[3]
	}
	return sum
}

func TestReadChecksumMatchesStepModel(t *testing.T) {
	for _, p := range []Parameters{
		{"read", "default", 304, 24, 32, 2}, {"read", "device_scope", 304, 2, 8, 1},
		{"read", "default", 160, 48, 32, 4}, {"read", "default", 8, 128, 8, 1}, {"read", "default", 96, 24, 8, 1},
	} {
		data, sums := p.expectedBuffers()
		for g := range p.waves() {
			for _, lane := range []int{0, 17, 63} {
				if want := stepModel(p, data, g, lane); sums[g*64+lane] != want {
					t.Fatalf("%+v wave %d lane %d: checksum %#x, want %#x", p, g, lane, sums[g*64+lane], want)
				}
			}
		}
		if data[p.slabs()*slabWords] != guardWord || sums[p.waves()*64] != guardWord {
			t.Fatalf("%+v: guard changed", p)
		}
	}
}

func TestWriteCoversWorkingSetOnly(t *testing.T) {
	p := Parameters{"write", "device_scope", 224, 24, 8, 2}
	data, sums := p.expectedBuffers()
	words := p.slabs() * slabWords
	for i, got := range data[:words] {
		if want := storeWord(i%slabWords/4, i%4); got != want {
			t.Fatalf("word %d: got %#x, want %#x", i, got, want)
		}
	}
	for i := range guardWords {
		if data[words+i] != guardWord || sums[p.waves()*64+i] != guardWord {
			t.Fatalf("guard %d changed", i)
		}
	}
	for i := range p.waves() * 64 {
		if sums[i] != untouchedWord {
			t.Fatalf("store kernel changed checksum word %d", i)
		}
	}
}
