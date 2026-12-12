// Package instructionstartup measures one empty wave after a code-placement
// conditioner from the same linked image.
package instructionstartup

import (
	"bytes"
	"debug/elf"
	_ "embed"
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	DefaultConditioner = "same_pc"
	targetSymbol       = "instruction_startup_target"
	waveSize           = 64
	regionBytes        = 4096
)

var conditionerSymbols = map[string]string{
	"same_pc":          targetSymbol,
	"same_region":      "instruction_startup_same_region",
	"different_region": "instruction_startup_different_region",
}

//go:embed instruction_startup.hsaco
var codeObject []byte

// State retains the queued probe sequence across checkpoints.
type State struct {
	benchmarks.Progress
	Context     gpuruntime.Context
	GPUs        []int
	Arch        arch.Type
	Conditioner string
}

type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	runtime *gpuruntime.Runtime
}

func NewBenchmark(runtime *gpuruntime.Runtime) *Benchmark {
	state := &State{Context: runtime.Init(), Conditioner: DefaultConditioner}
	return &Benchmark{
		State:      state,
		Checkpoint: benchmarks.NewCheckpoint(state, nil),
		runtime:    runtime,
	}
}

func CheckConditioner(conditioner string) error {
	if _, ok := conditionerSymbols[conditioner]; !ok {
		return fmt.Errorf("unsupported conditioner %q; expected same_pc, same_region, or different_region", conditioner)
	}
	return nil
}

func (b *Benchmark) SelectGPU(gpus []int) {
	b.GPUs = gpus
}

// SetUnifiedMemory has no effect because neither kernel has data buffers.
func (b *Benchmark) SetUnifiedMemory() {}

// loadEntries retains the linked relative addresses within .text, including
// the low 12 bits when the simulator maps the image at a page-aligned base.
// Both launch descriptors refer to one upload of the linked bytes.
func loadEntries(conditioner string) (first, target *insts.KernelCodeObject, err error) {
	if err := CheckConditioner(conditioner); err != nil {
		return nil, nil, err
	}
	executable, err := elf.NewFile(bytes.NewReader(codeObject))
	if err != nil {
		return nil, nil, fmt.Errorf("open startup image: %w", err)
	}
	defer executable.Close()
	text := executable.Section(".text")
	if text == nil {
		return nil, nil, fmt.Errorf("startup image has no .text section")
	}
	data, err := text.Data()
	if err != nil {
		return nil, nil, fmt.Errorf("read startup .text: %w", err)
	}
	base := text.Addr &^ (regionBytes - 1)
	padding := text.Addr - base
	image := make([]byte, padding+uint64(len(data)))
	copy(image[padding:], data)

	first = insts.LoadKernelCodeObjectFromBytes(codeObject, conditionerSymbols[conditioner])
	target = insts.LoadKernelCodeObjectFromBytes(codeObject, targetSymbol)
	for _, entry := range []*insts.KernelCodeObject{first, target} {
		if entry.Symbol.Value < text.Addr || entry.Symbol.Value-text.Addr >= uint64(len(data)) {
			return nil, nil, fmt.Errorf("entry %s is outside startup .text", entry.Symbol.Name)
		}
		entry.Data = image
		entry.KernelCodeEntryByteOffset = entry.Symbol.Value - base
	}

	return first, target, nil
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("instruction_startup requires -arch cdna3")
	}
	if len(b.GPUs) != 1 {
		return fmt.Errorf("instruction_startup requires one GPU; got %d", len(b.GPUs))
	}
	first, target, err := loadEntries(b.Conditioner)
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	queue := b.runtime.CreateCommandQueue(b.Context)
	grid, group := [3]uint32{waveSize, 1, 1}, [3]uint16{waveSize, 1, 1}
	for _, entry := range []*insts.KernelCodeObject{first, target} {
		b.runtime.EnqueueLaunchKernelWithSharedImage(
			queue, entry, grid, group, nil, kernels.FenceScopeAgent, kernels.FenceScopeAgent,
		)
	}
	return nil
}

// Step queues the conditioner and target on one ordered stream. The kernels
// deliberately have no outputs; their verified layout and dispatch lineage
// supply the execution evidence.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if b.Phase == 0 {
		if err := b.submit(); err != nil {
			return err
		}
		b.Phase++
	} else {
		b.Ended = true
	}
	return nil
}
