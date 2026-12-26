package insts

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"strings"
)

// LoadCDNAReplayImage loads the selected entry from a linked, instrumented
// wave64 image. Unlike legacy loaders, it requires the published dynamic
// symbols and matching HSA metadata. No symbol or descriptor inference.
func LoadCDNAReplayImage(raw []byte, arch, name string) (*KernelCodeObject, error) {
	image, err := openReplayELF(raw, arch)
	if err != nil {
		return nil, err
	}
	return image.entry(name)
}

type replayELF struct {
	*elf.File
	symbols []elf.Symbol
	mach    uint32
	arch    string
}

func openReplayELF(raw []byte, arch string) (*replayELF, error) {
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	mach := elfAMDGPUMach(raw)
	if f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != elf.EM_AMDGPU ||
		f.Type != elf.ET_DYN || !isCDNAMachine(mach) ||
		(mach == efAMDGPUMachGFX942 && arch != "gfx942") || (mach == efAMDGPUMachGFX950 && arch != "gfx950") {
		return nil, fmt.Errorf("expected linked %s AMDGPU ELF", arch)
	}
	symbols, err := f.DynamicSymbols()
	if err != nil {
		return nil, err
	}
	return &replayELF{f, symbols, mach, arch}, nil
}

func (image *replayELF) entry(name string) (*KernelCodeObject, error) {
	f, symbols, mach, arch := image.File, image.symbols, image.mach, image.arch
	entry, code, err := replaySymbol(f, symbols, name, ".text")
	if err != nil {
		return nil, err
	}
	kd, desc, err := replaySymbol(f, symbols, name+".kd", ".rodata")
	if err != nil {
		return nil, err
	}
	if len(desc) != 64 || kd.Value+binary.LittleEndian.Uint64(desc[16:]) != entry.Value ||
		len(code)%4 != 0 || entry.Value%256 != 0 {
		return nil, fmt.Errorf("invalid descriptor or entry for %q", name)
	}
	note, target := findKernelMetadata(name, f)
	processor, _, _ := strings.Cut(target, ":")
	if target != "" && processor != arch && !strings.HasSuffix(processor, "-"+arch) {
		return nil, fmt.Errorf("HSA target %q conflicts with ELF target %s", target, arch)
	}
	if note.Name != name || note.Symbol != name+".kd" ||
		note.WavefrontSize != 64 || note.KernargSize != binary.LittleEndian.Uint32(desc[8:]) {
		return nil, fmt.Errorf("inconsistent HSA metadata for %q", name)
	}
	meta := parseV5KernelDescriptor(desc, mach)
	applyAMDGPUNotes(meta, note, mach)
	meta.KernelCodeEntryByteOffset = 0
	if err := checkReplayRegisters(meta, desc, len(code)); err != nil {
		return nil, err
	}
	return &KernelCodeObject{KernelCodeObjectMeta: meta, Version: CodeObjectV5, Symbol: &entry, Data: code}, nil
}

func replaySymbol(f *elf.File, symbols []elf.Symbol, name, section string) (elf.Symbol, []byte, error) {
	var found elf.Symbol
	sec := f.Section(section)
	if sec == nil {
		return found, nil, fmt.Errorf("missing section %s", section)
	}
	for _, sym := range symbols {
		if sym.Name != name {
			continue
		}
		if found.Name != "" || int(sym.Section) >= len(f.Sections) || f.Sections[sym.Section] != sec ||
			sym.Value < sec.Addr || sym.Size == 0 || sym.Size > sec.Size || sym.Value-sec.Addr > sec.Size-sym.Size {
			return found, nil, fmt.Errorf("invalid or ambiguous symbol %q in %s", name, section)
		}
		found = sym
	}
	if found.Name == "" {
		return found, nil, fmt.Errorf("missing symbol %q", name)
	}
	data, err := sec.Data()
	if err != nil {
		return found, nil, err
	}
	i := found.Value - sec.Addr
	return found, data[i : i+found.Size], nil
}

func checkReplayRegisters(meta *KernelCodeObjectMeta, desc []byte, codeSize int) error {
	// The probes consume a kernarg pointer in s[0:1], preloaded SGPRs,
	// all three workgroup IDs and packed work-item IDs in v0.
	le := binary.LittleEndian
	rsrc2 := le.Uint32(desc[52:])
	preload := le.Uint16(desc[58:])
	length, offset := uint8(preload&127), preload>>7
	if le.Uint16(desc[56:]) != 8 || rsrc2&0x1f81 != 0x1380 ||
		(rsrc2>>1)&31 != 2+uint32(length) || length > 14 {
		return fmt.Errorf("unsupported clock probe register layout")
	}
	if length > 0 {
		if codeSize <= KernargPrologueBytes || uint64(offset+uint16(length))*4 > meta.KernargSegmentByteSize {
			return fmt.Errorf("invalid kernarg preload")
		}
		// Preserve explicit gfx950 requests for these validated images too.
		meta.KernargPreloadLength, meta.KernargPreloadOffset = length, offset
	}
	return nil
}
