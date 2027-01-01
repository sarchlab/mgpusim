package insts

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"strings"
)

type replayELF struct {
	*elf.File
	symbols    []elf.Symbol
	mach       uint32
	arch       string
	descriptor []byte
	address    uint64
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
	return &replayELF{File: f, symbols: symbols, mach: mach, arch: arch}, nil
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
	meta.ImageEnd = elfImageEnd(f)
	image.descriptor, image.address = desc, kd.Value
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
