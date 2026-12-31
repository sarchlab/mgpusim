package codefetchlatency

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

const warmerName = "_Z19bench_warmer_kernelPfyi"

// loadConditioned preserves the original linkage, including the intra-page
// offsets that limit instruction read-ahead. The suite launches the vector
// warmer across the GPU immediately before the measured kernel. Replay only
// its final s_endpgm, so the instruction cache reads ahead naturally across
// symbol boundaries. This does not simulate the warm-up's data or time.
func (b *Benchmark) loadConditioned() error {
	raw := b.WarmerImage
	obj, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("read warmer ELF: %w", err)
	}
	if b.Arch != arch.CDNA3 || obj.Machine != elf.EM_AMDGPU || obj.Type != elf.ET_DYN ||
		obj.Class != elf.ELFCLASS64 || raw[0x30] != cdna3HSACOBytes[0x30] {
		return fmt.Errorf("expected linked gfx942 HIP image and CDNA3")
	}
	text := obj.Section(".text")
	if text == nil {
		return fmt.Errorf("warmer .text missing")
	}
	data, err := text.Data()
	if err != nil {
		return fmt.Errorf("read warmer .text: %w", err)
	}
	symbols, err := obj.Symbols()
	if err != nil {
		return fmt.Errorf("read warmer symbols: %w", err)
	}
	name := KernelName(b.bodyOps())
	symbol := fmt.Sprintf("_Z%d%sPfffi", len(name), name)
	for _, required := range []string{symbol, warmerName} {
		if !slices.ContainsFunc(symbols, func(s elf.Symbol) bool {
			return s.Name == required && int(s.Section) < len(obj.Sections) && obj.Sections[s.Section] == text &&
				s.Value >= text.Addr && s.Value-text.Addr < uint64(len(data)) && s.Size >= 4 &&
				s.Size <= uint64(len(data))-(s.Value-text.Addr)
		}) {
			return fmt.Errorf("missing or invalid entry %s", required)
		}
	}
	target := insts.LoadKernelCodeObjectFromBytes(raw, symbol)
	warm := insts.LoadKernelCodeObjectFromBytes(raw, warmerName)
	if target == nil || warm == nil || target.Symbol == nil || warm.Symbol == nil {
		return fmt.Errorf("expected %s and %s in the linked HIP image", warmerName, name)
	}
	if err := linkEntries(text.Addr, data, warm, target); err != nil {
		return err
	}
	b.conditioner, b.hsaco = warm, target
	return nil
}

func linkEntries(start uint64, text []byte, warm, target *insts.KernelCodeObject) error {
	const regionBytes = 4096
	base := start &^ uint64(regionBytes-1)
	var end uint64
	for _, e := range []*insts.KernelCodeObject{warm, target} {
		s := e.Symbol
		if s.Value < start || s.Value-start >= uint64(len(text)) || s.Size < 4 ||
			s.Size > uint64(len(text))-(s.Value-start) || s.Size%4 != 0 || s.Value%4 != 0 ||
			e.KernargPreloadLength != 0 {
			return fmt.Errorf("incompatible linked entry %s", s.Name)
		}
		end = max(end, s.Value-start+s.Size)
	}
	last := warm.Symbol.Value - start + warm.Symbol.Size - 4
	const endpgm = 0xbf810000
	if binary.LittleEndian.Uint32(text[last:]) != endpgm {
		return fmt.Errorf("warmer must end with s_endpgm")
	}
	shared := make([]byte, start-base+end)
	copy(shared[start-base:], text[:end])
	warm.Data, target.Data = shared, shared
	warm.KernelCodeEntryByteOffset = start - base + last
	// The CU uses the entry plus the symbol size as its fetch boundary.
	// Only the terminal word is executed by the conditioner.
	warm.Symbol.Value = base + warm.KernelCodeEntryByteOffset
	warm.Symbol.Size = 4
	// The redirected conditioner no longer executes the archived entry.
	warm.SourceSHA256 = [32]byte{}
	target.KernelCodeEntryByteOffset = target.Symbol.Value - base
	return nil
}

func (b *Benchmark) enqueueConditioned(grid [3]uint32, group [3]uint16, args *KernelArgs) {
	// Preserve bench_warmer_run's grid. The terminal instruction needs no
	// memory or arguments, but the original descriptor still defines an ABI.
	wg := [3]uint32{4096 * 256, 1, 1}
	ws := [3]uint16{256, 1, 1}
	warmArgs := struct {
		_      [24]byte
		Launch benchmarks.GFX942LaunchDimensions
	}{Launch: benchmarks.NewGFX942LaunchDimensions(wg, ws)}
	const agent = kernels.FenceScopeAgent
	b.rt.EnqueueLaunchKernelWithSharedImage(b.Queue, b.conditioner, wg, ws, &warmArgs, agent, agent)
	b.rt.EnqueueLaunchKernelWithSharedImage(b.Queue, b.hsaco, grid, group, args, agent, agent)
}
