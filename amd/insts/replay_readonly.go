package insts

import (
	"debug/elf"
	"fmt"
	"strings"
)

// ReplayReadOnly describes the authorized .rodata objects in a wave-clock
// archive. Virtual addresses survive checkpoints independently of host ELF
// handles and of the device address chosen for any particular upload.
type ReplayReadOnly struct {
	Address, Size uint64
	Descriptor    uint64
	Symbols       map[string]ReadOnlyRange
}

// ReadOnlyRange is an ELF symbol extent in virtual address space.
type ReadOnlyRange struct {
	Address, Size uint64
}

// LoadCDNAReplayArchive validates the archive ranges against both symbol tables.
// Only the captured .rodata is linked. The original image can have different
// instructions and descriptors, even inside the same read-only segment.
func LoadCDNAReplayArchive(
	raw []byte, arch, name string, ranges [][]uint64,
) (*KernelCodeObject, ReplayReadOnly, error) {
	f, err := openReplayELF(raw, arch)
	if err != nil {
		return nil, ReplayReadOnly{}, err
	}
	code, err := f.entry(name)
	if err != nil {
		return nil, ReplayReadOnly{}, err
	}
	section := f.Section(".rodata")
	if section == nil || section.Addr+section.Size < section.Addr {
		return nil, ReplayReadOnly{}, fmt.Errorf("invalid replay .rodata")
	}
	symbols, err := f.replayObjects(section, ranges)
	if err != nil {
		return nil, ReplayReadOnly{}, err
	}
	if len(symbols) == 0 {
		return code, ReplayReadOnly{}, nil
	}
	if section.Type != elf.SHT_PROGBITS || section.Flags&(elf.SHF_ALLOC|elf.SHF_WRITE) != elf.SHF_ALLOC {
		return nil, ReplayReadOnly{}, fmt.Errorf("expected allocated read-only replay data")
	}
	for _, s := range f.Sections {
		if s.Type == elf.SHT_REL || s.Type == elf.SHT_RELA { //nolint:misspell // ELF relocation section.
			return nil, ReplayReadOnly{}, fmt.Errorf("replay of read-only data requires a fully linked image")
		}
	}
	data, err := section.Data()
	if err != nil {
		return nil, ReplayReadOnly{}, err
	}
	if err := code.linkReadOnly(section, data, len(raw)); err != nil {
		return nil, ReplayReadOnly{}, err
	}
	d := ReplayReadOnly{Address: section.Addr, Size: section.Size, Symbols: symbols}
	for _, s := range f.symbols {
		if s.Name == name+".kd" {
			d.Descriptor = s.Value
			break
		}
	}
	return code, d, nil
}

func (f *replayELF) replayObjects(
	section *elf.Section, ranges [][]uint64,
) (map[string]ReadOnlyRange, error) {
	static, err := f.Symbols()
	if err != nil && err != elf.ErrNoSymbols {
		return nil, err
	}
	byName := make(map[string]ReadOnlyRange)
	expected := make(map[ReadOnlyRange]bool)
	var descriptors []uint64
	for _, s := range append(f.symbols, static...) {
		if int(s.Section) >= len(f.Sections) {
			continue
		}
		sec := f.Sections[s.Section]
		if len(ranges) != 0 && elf.ST_TYPE(s.Info) == elf.STT_OBJECT && s.Size != 0 &&
			sec.Flags&(elf.SHF_ALLOC|elf.SHF_WRITE) == elf.SHF_ALLOC|elf.SHF_WRITE {
			// HIP emits a single-byte compilation-unit marker in .bss.
			if sec.Name != ".bss" || sec.Size != 1 || !strings.HasPrefix(s.Name, "__hip_cuid_") {
				return nil, fmt.Errorf("unsupported writable object %q", s.Name)
			}
		}
		if sec != section || s.Name == "" {
			continue
		}
		if strings.HasSuffix(s.Name, ".kd") {
			descriptors = append(descriptors, s.Value)
			continue
		}
		if elf.ST_TYPE(s.Info) != elf.STT_OBJECT || s.Size == 0 {
			continue
		}
		r := ReadOnlyRange{s.Value, s.Size}
		if other, ok := byName[s.Name]; ok && other != r {
			return nil, fmt.Errorf("ambiguous read-only symbol %q", s.Name)
		}
		byName[s.Name], expected[r] = r, true
	}
	if err := validateReadOnlyRanges(section, ranges, expected, descriptors); err != nil {
		return nil, err
	}
	return byName, nil
}

func validateReadOnlyRanges(
	section *elf.Section, ranges [][]uint64, expected map[ReadOnlyRange]bool, descriptors []uint64,
) error {
	if len(expected) != len(ranges) {
		return fmt.Errorf("constant ranges differ from ELF objects")
	}
	end := section.Addr
	for _, pair := range ranges {
		if len(pair) != 2 || pair[0] < end || pair[0] > section.Addr+section.Size ||
			pair[1] > section.Addr+section.Size-pair[0] || !expected[ReadOnlyRange{pair[0], pair[1]}] {
			return fmt.Errorf("invalid or overlapping read-only constant range")
		}
		end = pair[0] + pair[1]
		for _, addr := range descriptors {
			if addr < end && (addr >= pair[0] || pair[0]-addr < 64) {
				return fmt.Errorf("read-only constant overlaps a kernel descriptor")
			}
		}
	}
	return nil
}

// Initialize copies only the prefixes written by the host loader. The caller
// provides a private restored copy of the archived image for this launch.
func (d ReplayReadOnly) Initialize(code, original *KernelCodeObject) error {
	// wave-clock-v1 inserts a 256-byte probe before the original body.
	// The entry moves even when the preload prologue precedes the probe.
	const probeBytes = 256
	if len(d.Symbols) == 0 || original.Symbol.Value < probeBytes || original.Symbol.Value-probeBytes != code.Symbol.Value {
		return fmt.Errorf("unsupported source image with linked data")
	}
	if !original.LinkedReadOnlyData {
		// Other entries from this ELF can use the ordinary text loader.
		return nil
	}
	s := original.readOnly
	if s == nil || s.address != d.Address || s.size != d.Size ||
		s.entryOffset != original.KernelCodeEntryByteOffset {
		return fmt.Errorf("unsupported source image with linked data")
	}
	base := min(d.Address, code.Symbol.Value)
	for _, u := range s.updates {
		symbol, ok := d.Symbols[u.name]
		if !ok || symbol != (ReadOnlyRange{u.address, u.size}) || uint64(len(u.data)) > u.size {
			return fmt.Errorf("invalid read-only initialization for %q", u.name)
		}
		at := u.address - base
		if at > uint64(len(code.Data)) || u.size > uint64(len(code.Data))-at {
			return fmt.Errorf("truncated read-only object %q", u.name)
		}
		copy(code.Data[at:], u.data)
	}
	return nil
}
