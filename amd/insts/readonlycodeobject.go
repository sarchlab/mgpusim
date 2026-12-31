package insts

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"fmt"
	"log"
)

// LoadGFX942KernelWithReadOnlyData loads linked code and its read-only data at
// the original relative addresses. This is needed for PC-relative references
// to a constant lookup table. Writable state and dynamic relocations require
// an ELF loader with additional support.
func LoadGFX942KernelWithReadOnlyData(
	data []byte, name string, constantsByName ...ReadOnlyConstant,
) *KernelCodeObject {
	if elfAMDGPUMach(data) != efAMDGPUMachGFX942 {
		log.Panic("expected a linked CDNA code object")
	}
	return LoadCDNAKernelWithReadOnlyData(data, name, constantsByName...)
}

// LoadCDNAKernelWithReadOnlyData preserves linked gfx942 or gfx950 constants.
func LoadCDNAKernelWithReadOnlyData(data []byte, name string, constantsByName ...ReadOnlyConstant) *KernelCodeObject {
	executable, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		log.Panicf("open CDNA code object: %v", err)
	}
	defer executable.Close()

	if executable.Machine != elf.EM_AMDGPU || executable.Type != elf.ET_DYN ||
		!isCDNAMachine(elfAMDGPUMach(data)) {
		log.Panic("expected a linked CDNA code object")
	}
	if executable.Section(".rela.dyn") != nil || executable.Section(".rel.dyn") != nil {
		log.Panic("CDNA kernel with read-only data requires a fully linked image")
	}
	code := loadKernelCodeObjectFromELF(executable, name, elfAMDGPUMach(data))
	if code == nil || code.Symbol == nil {
		log.Panicf("kernel %q is unavailable", name)
	}
	section := executable.Section(".rodata")
	if section == nil || section.Flags&elf.SHF_WRITE != 0 || section.Flags&elf.SHF_ALLOC == 0 {
		log.Panicf("kernel %q is missing its read-only data", name)
	}
	constants, err := section.Data()
	if err != nil {
		log.Panicf("read CDNA constants: %v", err)
	}
	updates := applyReadOnlyConstants(executable, section, constants, constantsByName)
	if err := code.linkReadOnly(section, constants, len(data)); err != nil {
		log.Panic(err)
	}
	code.SourceSHA256 = sha256.Sum256(data)
	code.readOnly = &readOnlySource{section.Addr, section.Size, code.KernelCodeEntryByteOffset, updates}
	return code
}

// linkReadOnly keeps PC-relative references intact even when instrumentation
// moves the entry point. Each upload gets its own section and instruction bytes.
func (code *KernelCodeObject) linkReadOnly(section *elf.Section, constants []byte, elfSize int) error {
	entry := code.Symbol.Value
	base := min(section.Addr, entry)
	end := max(section.Addr+uint64(len(constants)), entry+uint64(len(code.Data)))
	if section.Addr+section.Size < section.Addr || entry+uint64(len(code.Data)) < entry ||
		end-base > uint64(elfSize)*4 ||
		(section.Addr < entry+uint64(len(code.Data)) && entry < section.Addr+section.Size) {
		return fmt.Errorf("invalid linked range for CDNA kernel %q", code.Symbol.Name)
	}
	image := make([]byte, end-base)
	copy(image[section.Addr-base:], constants)
	copy(image[entry-base:], code.Data)
	code.LinkedReadOnlyData = true
	code.Data = image
	code.KernelCodeEntryByteOffset = entry - base
	return nil
}

type readOnlySource struct {
	address, size, entryOffset uint64
	updates                    []readOnlyUpdate
}

type readOnlyUpdate struct {
	name          string
	address, size uint64
	data          []byte
}

// ReadOnlyConstant initializes a named .rodata object before a code image is
// uploaded. Data can initialize all or a leading portion of the symbol.
type ReadOnlyConstant struct {
	Name string
	Data []byte
}

func applyReadOnlyConstants(
	file *elf.File, section *elf.Section, data []byte, patches []ReadOnlyConstant,
) []readOnlyUpdate {
	var updates []readOnlyUpdate
	if len(patches) == 0 {
		return nil
	}
	symbols, err := file.Symbols()
	if err != nil {
		log.Panicf("read CDNA data symbols: %v", err)
	}
	for _, patch := range patches {
		var target *elf.Symbol
		for i, symbol := range symbols {
			if symbol.Name == patch.Name && elf.ST_TYPE(symbol.Info) == elf.STT_OBJECT &&
				int(symbol.Section) < len(file.Sections) && file.Sections[symbol.Section] == section {
				target = &symbols[i]
				break
			}
		}
		if target == nil || target.Value < section.Addr || uint64(len(patch.Data)) > target.Size ||
			target.Value-section.Addr > uint64(len(data)) ||
			uint64(len(patch.Data)) > uint64(len(data))-(target.Value-section.Addr) {
			log.Panicf("invalid CDNA read-only constant %q", patch.Name)
		}
		copy(data[target.Value-section.Addr:], patch.Data)
		updates = append(updates, readOnlyUpdate{patch.Name, target.Value, target.Size, bytes.Clone(patch.Data)})
	}
	return updates
}
