package insts

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"log"
	"os"
)

// CodeObjectVersion represents the AMDGPU code object version
type CodeObjectVersion int

const (
	// CodeObjectV2 is the legacy code object format (GCN3)
	CodeObjectV2 CodeObjectVersion = 2
	// CodeObjectV3 is the code object format with 256-byte header
	CodeObjectV3 CodeObjectVersion = 3
	// CodeObjectV5 is the new code object format (GFX9+)
	CodeObjectV5 CodeObjectVersion = 5

	// KernargPrologueBytes is the compatibility entry sequence reserved
	// by the gfx942 ABI for firmware without kernarg preloading.
	KernargPrologueBytes = 256
)

// An KernelCodeObject is the kernel code to be executed on an AMD GPU
type KernelCodeObject struct {
	// SourceSHA256 identifies the complete source ELF when loaded from bytes.
	// It is host provenance only, not part of the executable upload.
	SourceSHA256 [32]byte
	// LinkedReadOnlyData records that the host loader included .rodata.
	// The entry offset can still be zero when the data follows the code.
	LinkedReadOnlyData bool
	// Host-only provenance for replaying the symbol prefixes applied by the
	// original loader. The uploaded image already contains the values.
	readOnly *readOnlySource
	*KernelCodeObjectMeta
	Symbol  *elf.Symbol
	Data    []byte // Instruction data only (no header)
	Version CodeObjectVersion
}

// KernelCodeObjectMeta contains the metadata of an HSACO kernel
// This struct is populated from either V2/V3 header or V5 kernel descriptor
type KernelCodeObjectMeta struct {
	// ImageEnd is the exclusive PT_LOAD extent including zero-fill.
	// The runtime supplies ImageOffset for the code bytes it actually uploads.
	// These describe the original image, not a change to GPU allocations.
	ImageEnd, ImageOffset uint64

	// Common fields across versions
	ComputePgmRsrc1        uint32
	ComputePgmRsrc2        uint32
	ComputePgmRsrc3        uint32 // V5 only, 0 for V2/V3
	KernargSegmentByteSize uint64
	// The gfx942 descriptor counts preloaded arguments in dwords.
	// A supported nonzero request promises a KernargPrologueBytes
	// compatibility entry. Zero length keeps the software entry.
	KernargPreloadLength uint8
	KernargPreloadOffset uint16
	// KernargSegmentAlign is the alignment, in bytes and a power of two, that
	// the kernel requires of its kernarg segment: the largest alignment of
	// its arguments. V2/V3 headers record it as a log2 byte and the V5
	// metadata note as .kernarg_segment_align; it is 0 when neither does.
	KernargSegmentAlign    uint64
	GroupSegmentByteSize   uint32
	PrivateSegmentByteSize uint32

	// Kernel entry point offset (from start of code object)
	// For V2/V3: typically 256 (instructions after header)
	// For V5: typically 0 (instructions at start of .text)
	KernelCodeEntryByteOffset uint64

	// Flags/Properties - unified from V2/V3 Flags and V5 KernelCodeProperties
	EnableSgprPrivateSegmentBuffer bool
	EnableSgprDispatchPtr          bool
	EnableSgprQueuePtr             bool
	EnableSgprKernargSegmentPtr    bool
	EnableSgprDispatchID           bool
	EnableSgprFlatScratchInit      bool
	EnableSgprPrivateSegmentSize   bool
	EnableSgprGridWorkgroupCountX  bool
	EnableSgprGridWorkgroupCountY  bool
	EnableSgprGridWorkgroupCountZ  bool

	// V2/V3 specific fields (kept for compatibility)
	CodeVersionMajor       uint32
	CodeVersionMinor       uint32
	MachineKind            uint16
	MachineVersionMajor    uint16
	MachineVersionMinor    uint16
	MachineVersionStepping uint16
	WFSgprCount            uint16
	WIVgprCount            uint16
}

// newKernelCodeObjectFromEntireTextSection creates a KernelCodeObject from raw kernel data.
// The data should start with the 256-byte V2/V3 header followed by instructions.
// This is an internal helper used by the load functions.
func newKernelCodeObjectFromEntireTextSection(data []byte) *KernelCodeObject {
	o := new(KernelCodeObject)

	if len(data) >= 256 && isV2V3Header(data) {
		// V2/V3 format: 256-byte header followed by instructions
		o.KernelCodeObjectMeta = parseV2V3Header(data)
		o.Data = data[256:] // Instructions start after 256-byte header
		// Since we strip the 256-byte header from Data, the entry offset is now 0
		o.KernelCodeObjectMeta.KernelCodeEntryByteOffset = 0
		o.Version = CodeObjectV3
	} else {
		// Fallback: treat entire data as instructions
		o.Data = data
		o.KernelCodeObjectMeta = new(KernelCodeObjectMeta)
		o.Version = CodeObjectV5
	}

	return o
}

// LoadKernelCodeObjectFromFS loads a kernel from an HSACO file by path.
// If kernelName is empty, auto-detects single-kernel ELFs or panics for multi-kernel.
func LoadKernelCodeObjectFromFS(filePath, kernelName string) *KernelCodeObject {
	data, err := os.ReadFile(filePath)
	if err != nil {
		log.Fatal(err)
	}

	return LoadKernelCodeObjectFromBytes(data, kernelName)
}

// LoadKernelCodeObjectFromBytes loads a kernel from embedded HSACO bytes.
// If kernelName is empty, auto-detects single-kernel ELFs or panics for multi-kernel.
func LoadKernelCodeObjectFromBytes(data []byte, kernelName string) *KernelCodeObject {
	reader := bytes.NewReader(data)
	executable, err := elf.NewFile(reader)
	if err != nil {
		log.Fatal(err)
	}

	// The V5 kernel descriptor does not record the GPU generation; recover it
	// from the ELF e_flags (EF_AMDGPU_MACH) and thread it into the parser so
	// gfx8 (GCN3) and gfx9+/CDNA V5 kernels get the right SGPR/work-item layout.
	co := loadKernelCodeObjectFromELF(executable, kernelName, elfAMDGPUMach(data))
	co.SourceSHA256 = sha256.Sum256(data)
	return co
}

// elfAMDGPUMach returns the EF_AMDGPU_MACH field (the low byte of e_flags) from
// a 64-bit little-endian ELF header, or 0 if the data is too short.
func elfAMDGPUMach(data []byte) uint32 {
	const eFlagsOffset = 0x30
	if len(data) < eFlagsOffset+4 {
		return 0
	}
	return binary.LittleEndian.Uint32(data[eFlagsOffset:eFlagsOffset+4]) & 0xff
}

// amdgpuMachToVersionMajor maps an EF_AMDGPU_MACH machine id to the GPU
// generation major number (the N in gfxN..):
//
//	0x28-0x2b => 8  (gfx8 / GCN3-4, e.g. gfx803)
//	0x2c-0x4f => 9  (gfx9 / GCN5 & CDNA, e.g. gfx900, gfx942)
//
// Returns 0 for machine ids outside these ranges (older/unknown), which callers
// treat as "assume packed work-item IDs" to preserve gfx9+/CDNA behavior.
func amdgpuMachToVersionMajor(mach uint32) uint16 {
	switch {
	case mach >= 0x28 && mach <= 0x2b:
		return 8
	case mach >= 0x2c && mach <= 0x4f:
		return 9
	default:
		return 0
	}
}

// LoadKernelCodeObjectFromELF loads a kernel from an already-opened ELF file.
// If kernelName is empty, auto-detects single-kernel ELFs or panics for multi-kernel.
func LoadKernelCodeObjectFromELF(elfFile *elf.File, kernelName string) *KernelCodeObject {
	// e_flags is unavailable from an already-parsed *elf.File; pass 0 (unknown
	// generation), which the V5 parser treats as gfx9+/CDNA (packed work-item
	// IDs, main's default layout).
	return loadKernelCodeObjectFromELF(elfFile, kernelName, 0)
}

// loadKernelCodeObjectFromELF extracts a kernel from an ELF file.
// If kernelName is empty:
//   - For single-kernel ELFs: uses the only kernel
//   - For multi-kernel ELFs: panics with helpful message listing available kernels
//
//nolint:gocognit,funlen
func loadKernelCodeObjectFromELF(executable *elf.File, kernelName string, machID uint32) *KernelCodeObject {
	textSection := executable.Section(".text")
	if textSection == nil {
		log.Fatal(".text section not found in ELF file")
	}

	textSectionData, err := textSection.Data()
	if err != nil {
		log.Fatal(err)
	}

	// Get .rodata section for V5 kernel descriptors
	var rodataSection *elf.Section
	var rodataSectionData []byte
	rodataSection = executable.Section(".rodata")
	if rodataSection != nil {
		rodataSectionData, _ = rodataSection.Data()
	}

	// Get symbols to find kernels
	symbols, err := executable.Symbols()
	if err != nil {
		// No symbol table - treat entire .text as single kernel
		return newKernelCodeObjectFromEntireTextSection(textSectionData)
	}

	// Tensile assembly entries omit .size. Restrict inference to the requested
	// linked AMDGPU function, never a local label in its body.
	if kernelName != "" && executable.Machine == elf.EM_AMDGPU && executable.Type == elf.ET_DYN {
		inferEntrySize(symbols, kernelName, textSection)
	}

	// Find kernel symbols (functions in .text section)
	var kernelSymbols []elf.Symbol
	for _, sym := range symbols {
		if sym.Section == elf.SHN_UNDEF {
			continue
		}
		if int(sym.Section) >= len(executable.Sections) {
			continue
		}
		sec := executable.Sections[sym.Section]
		if sec.Name == ".text" && sym.Size > 0 {
			kernelSymbols = append(kernelSymbols, sym)
		}
	}

	// If no kernel name specified, handle auto-detect
	if kernelName == "" {
		if len(kernelSymbols) == 0 {
			// No symbols found - use entire .text section
			return newKernelCodeObjectFromEntireTextSection(textSectionData)
		} else if len(kernelSymbols) == 1 {
			// Single kernel - use it
			kernelName = kernelSymbols[0].Name
		} else {
			// Multiple kernels - error with helpful message
			names := make([]string, len(kernelSymbols))
			for i, sym := range kernelSymbols {
				names[i] = sym.Name
			}
			log.Fatalf("multiple kernels found in ELF file, specify kernel name. Available: %v", names)
		}
	}

	// Find the specified kernel
	for _, symbol := range kernelSymbols {
		if symbol.Name == kernelName {
			// Extract kernel data using symbol offset and size
			// symbol.Value is the virtual address; textSection.Addr is the section's virtual address
			offset := symbol.Value - textSection.Addr
			kernelData := textSectionData[offset : offset+symbol.Size]
			symbolCopy := symbol

			// FIX: Check for V5 kernel descriptor FIRST, before V2/V3 detection.
			//
			// Background: V5 (AMDHSA Code Object V4+) kernels store their
			// metadata in a 64-byte kernel descriptor in the .rodata section,
			// identified by a "<kernelName>.kd" symbol. The .text section
			// contains only raw instructions with no header.
			//
			// V2/V3 kernels embed a 256-byte header at the start of .text
			// data, identified by signature bytes (CodeVersionMajor=1,
			// CodeVersionMinor<=2, MachineKind=1).
			//
			// The old code called isV2V3Header() first, which could produce
			// false positives when V5 kernel instructions happened to start
			// with bytes matching the V2/V3 signature. This caused the first
			// 256 bytes of real instructions to be stripped, corrupting the
			// kernel (see: stencil2d page fault bug).
			//
			// By checking for V5 descriptors first, we avoid the false
			// positive entirely: if a .kd symbol exists, the kernel is
			// definitively V5 and we use the raw .text data as-is.
			note, target := kernelMetadataNote(kernelName, executable, machID)
			if v5Meta := findV5KernelDescriptor(
				kernelName, symbols, executable,
				rodataSection, rodataSectionData, target,
			); v5Meta != nil {
				// Override WFSgprCount/WIVgprCount from ELF metadata
				// symbols if available. The compute_pgm_rsrc1 field
				// may have incorrect granulated counts for V5 (AMDHSA
				// Code Object V4+) kernels. The authoritative register
				// counts come from the assembler-generated metadata
				// symbols: <kernel>.numbered_sgpr and <kernel>.num_vgpr.
				overrideRegisterCountsFromSymbols(
					v5Meta, kernelName, symbols,
				)
				// The HSA metadata note records the alignment of the kernarg
				// segment, and for linked gfx942 images, which may omit the
				// assembler's resource symbols, the register usage too.
				applyAMDGPUNotes(v5Meta, note, target)

				// The kernel_code_entry_byte_offset in the .kd descriptor
				// is measured from the descriptor's own address to the
				// kernel entry (entry_va - kd_va). MGPUSim, however, copies
				// only the kernel's .text bytes (starting exactly at the
				// entry symbol) and sets PC = KernelObject +
				// KernelCodeEntryByteOffset. Since co.Data already begins at
				// the entry instruction, the offset into it is 0. Leaving the
				// raw .kd value here would push the PC far past the code and
				// execute unrelated memory (an infinite hang).
				v5Meta.KernelCodeEntryByteOffset = 0
				v5Meta.ImageEnd = elfImageEnd(executable)

				co := new(KernelCodeObject)
				co.Data = kernelData // V5: entire kernel data is instructions
				co.KernelCodeObjectMeta = v5Meta
				co.Version = CodeObjectV5
				co.Symbol = &symbolCopy
				return co
			}

			// No V5 descriptor found — fall back to V2/V3 detection
			co := newKernelCodeObjectFromEntireTextSection(kernelData)
			co.Symbol = &symbolCopy
			return co
		}
	}

	log.Fatalf("kernel '%s' not found in ELF file", kernelName)
	return nil
}

func inferEntrySize(symbols []elf.Symbol, name string, text *elf.Section) {
	for i, sym := range symbols {
		if sym.Name != name || sym.Size != 0 || elf.ST_TYPE(sym.Info) != elf.STT_FUNC ||
			sym.Value < text.Addr || sym.Value-text.Addr >= text.Size {
			continue
		}
		end := text.Addr + text.Size
		for _, other := range symbols {
			if other.Section == sym.Section && elf.ST_TYPE(other.Info) == elf.STT_FUNC &&
				other.Value > sym.Value && other.Value < end {
				end = other.Value
			}
		}
		symbols[i].Size = end - sym.Value
		return
	}
}

// overrideRegisterCountsFromSymbols uses ELF metadata symbols to set
// accurate SGPR/VGPR counts, overriding the (potentially incorrect)
// values from compute_pgm_rsrc1.
//
// For AMDHSA Code Object V4+ (V5), the LLVM assembler emits symbols:
//   - <kernel>.numbered_sgpr  → number of SGPRs actually used
//   - <kernel>.num_vgpr       → number of VGPRs actually used
//
// The compute_pgm_rsrc1 granulated counts may be zero or inaccurate
// for extern "C" HIP kernels, causing wavefronts to overlap their
// SGPR allocations.
func overrideRegisterCountsFromSymbols(
	meta *KernelCodeObjectMeta,
	kernelName string,
	symbols []elf.Symbol,
) {
	sgprSymName := kernelName + ".numbered_sgpr"
	vgprSymName := kernelName + ".num_vgpr"

	for _, sym := range symbols {
		switch sym.Name {
		case sgprSymName:
			// sym.Value = number of SGPRs used. Add 2 for VCC which
			// is always implicitly allocated on top of numbered SGPRs.
			sgprCount := uint16(sym.Value) + 2
			// Round up to multiple of 8 (allocation granularity)
			sgprCount = ((sgprCount + 7) / 8) * 8
			if sgprCount > meta.WFSgprCount {
				meta.WFSgprCount = sgprCount
			}
		case vgprSymName:
			vgprCount := uint16(sym.Value)
			// Round up to multiple of 4 (allocation granularity)
			vgprCount = ((vgprCount + 3) / 4) * 4
			if vgprCount > meta.WIVgprCount {
				meta.WIVgprCount = vgprCount
			}
		}
	}
}

// findV5KernelDescriptor looks for a V5 kernel descriptor (.kd symbol) in .rodata.
// Returns the parsed metadata if found, or nil if this kernel has no V5 descriptor.
func findV5KernelDescriptor(
	kernelName string,
	symbols []elf.Symbol,
	executable *elf.File,
	rodataSection *elf.Section,
	rodataSectionData []byte,
	machID uint32,
) *KernelCodeObjectMeta {
	if rodataSection == nil || rodataSectionData == nil {
		return nil
	}

	kdSymbolName := kernelName + ".kd"
	for _, sym := range symbols {
		if sym.Name == kdSymbolName && sym.Size == 64 {
			if int(sym.Section) < len(executable.Sections) {
				sec := executable.Sections[sym.Section]
				if sec.Name == ".rodata" {
					kdOffset := sym.Value - rodataSection.Addr
					if kdOffset+64 <= uint64(len(rodataSectionData)) {
						kdData := rodataSectionData[kdOffset : kdOffset+64]
						return parseV5KernelDescriptor(kdData, machID)
					}
				}
			}
			break
		}
	}

	return nil
}

// isV2V3Header checks if data looks like a V2/V3 kernel header.
//
// This performs multi-field validation to reduce false positives.
// A real V2/V3 header has specific structure beyond just the first 10 bytes:
//   - CodeVersionMajor (offset 0-3) = 1
//   - CodeVersionMinor (offset 4-7) = 0, 1, or 2
//   - MachineKind (offset 8-9) = 1 (AMDGPU)
//   - MachineVersionMajor (offset 10-11) = known GPU generation (7, 8, 9, etc.)
//   - KernelCodeEntryByteOffset (offset 16-23) = 256 (instructions follow header)
func isV2V3Header(data []byte) bool {
	if len(data) < 256 {
		return false
	}

	codeVersionMajor := binary.LittleEndian.Uint32(data[0:4])
	codeVersionMinor := binary.LittleEndian.Uint32(data[4:8])
	machineKind := binary.LittleEndian.Uint16(data[8:10])

	// Primary signature check
	if codeVersionMajor != 1 || codeVersionMinor > 2 || machineKind != 1 {
		return false
	}

	// Secondary validation: MachineVersionMajor should be a known AMD GPU
	// generation. Valid values: 7 (GCN3/Sea Islands), 8 (GCN4/Volcanic Islands),
	// 9 (GCN5/Vega). Values outside this range indicate this is not a real header.
	machineVersionMajor := binary.LittleEndian.Uint16(data[10:12])
	if machineVersionMajor < 7 || machineVersionMajor > 9 {
		return false
	}

	// Tertiary validation: KernelCodeEntryByteOffset must be 256 for V2/V3 headers.
	// This is the offset from the start of the code object to the first instruction,
	// which is always immediately after the 256-byte header.
	kernelCodeEntryByteOffset := binary.LittleEndian.Uint64(data[16:24])
	if kernelCodeEntryByteOffset != 256 {
		return false
	}

	return true
}

// parseV2V3Header parses the 256-byte V2/V3 kernel header
func parseV2V3Header(data []byte) *KernelCodeObjectMeta {
	meta := new(KernelCodeObjectMeta)

	// Parse fields from 256-byte header using little-endian
	meta.CodeVersionMajor = binary.LittleEndian.Uint32(data[0:4])
	meta.CodeVersionMinor = binary.LittleEndian.Uint32(data[4:8])
	meta.MachineKind = binary.LittleEndian.Uint16(data[8:10])
	meta.MachineVersionMajor = binary.LittleEndian.Uint16(data[10:12])
	meta.MachineVersionMinor = binary.LittleEndian.Uint16(data[12:14])
	meta.MachineVersionStepping = binary.LittleEndian.Uint16(data[14:16])
	meta.KernelCodeEntryByteOffset = binary.LittleEndian.Uint64(data[16:24])
	// KernelCodePrefetchByteOffset at 24:32 (skip)
	// KernelCodePrefetchByteSize at 32:40 (skip)
	// MaxScratchBackingMemoryByteSize at 40:48 (skip)
	meta.ComputePgmRsrc1 = binary.LittleEndian.Uint32(data[48:52])
	meta.ComputePgmRsrc2 = binary.LittleEndian.Uint32(data[52:56])

	flags := binary.LittleEndian.Uint32(data[56:60])
	meta.EnableSgprPrivateSegmentBuffer = (flags & (1 << 0)) != 0
	meta.EnableSgprDispatchPtr = (flags & (1 << 1)) != 0
	meta.EnableSgprQueuePtr = (flags & (1 << 2)) != 0
	meta.EnableSgprKernargSegmentPtr = (flags & (1 << 3)) != 0
	meta.EnableSgprDispatchID = (flags & (1 << 4)) != 0
	meta.EnableSgprFlatScratchInit = (flags & (1 << 5)) != 0
	meta.EnableSgprPrivateSegmentSize = (flags & (1 << 6)) != 0
	meta.EnableSgprGridWorkgroupCountX = (flags & (1 << 7)) != 0
	meta.EnableSgprGridWorkgroupCountY = (flags & (1 << 8)) != 0
	meta.EnableSgprGridWorkgroupCountZ = (flags & (1 << 9)) != 0

	meta.PrivateSegmentByteSize = binary.LittleEndian.Uint32(data[60:64])
	meta.GroupSegmentByteSize = binary.LittleEndian.Uint32(data[64:68])
	// GDSSegmentByteSize at 68:72 (skip)
	meta.KernargSegmentByteSize = binary.LittleEndian.Uint64(data[72:80])
	// WGFBarrierCount at 80:84 (skip)
	meta.WFSgprCount = binary.LittleEndian.Uint16(data[84:86])
	meta.WIVgprCount = binary.LittleEndian.Uint16(data[86:88])
	// Reserved VGPR and SGPR ranges and debug SGPRs at 88:100 (skip)
	// kernarg_segment_alignment at 100 is the log2 of the alignment in bytes.
	if log2Align := data[100]; log2Align < 64 {
		meta.KernargSegmentAlign = uint64(1) << log2Align
	}

	return meta
}

// parseV5KernelDescriptor parses the 64-byte V5 kernel descriptor
func parseV5KernelDescriptor(data []byte, machID uint32) *KernelCodeObjectMeta {
	meta := new(KernelCodeObjectMeta)

	// V5 Kernel Descriptor layout (64 bytes):
	// 0:4   - group_segment_fixed_size
	// 4:8   - private_segment_fixed_size
	// 8:12  - kernarg_size
	// 12:16 - reserved
	// 16:24 - kernel_code_entry_byte_offset
	// 24:32 - reserved
	// 32:44 - reserved
	// 44:48 - compute_pgm_rsrc3
	// 48:52 - compute_pgm_rsrc1
	// 52:56 - compute_pgm_rsrc2
	// 56:58 - kernel_code_properties
	// 58:60 - kernarg_preload
	// 60:64 - reserved

	meta.GroupSegmentByteSize = binary.LittleEndian.Uint32(data[0:4])
	meta.PrivateSegmentByteSize = binary.LittleEndian.Uint32(data[4:8])
	meta.KernargSegmentByteSize = uint64(binary.LittleEndian.Uint32(data[8:12]))
	meta.KernelCodeEntryByteOffset = binary.LittleEndian.Uint64(data[16:24])
	parseV5Resources(meta, data, machID)

	// For V5 (AMDHSA Code Object V4+) kernel descriptors:
	// The kernel_code_properties field and compute_pgm_rsrc2 may not
	// accurately reflect all SGPR setup requirements, especially for
	// kernels compiled with extern "C". Instead of relying solely on
	// the property flags, we use a practical approach:
	//
	// 1. If kernarg_size > 0, the kernel needs a kernarg segment pointer
	// 2. Workgroup ID and work-item ID enables come from compute_pgm_rsrc2
	// 3. We disable unused/deprecated SGPR features (dispatch ptr, queue ptr, etc.)
	//
	// SGPR layout selection: clang's gfx803 OpenCL COV5 output reserves
	// s[0:3] for the private segment buffer and places the kernarg pointer
	// at s[4:5], with the workgroup-id SGPRs following (wg id x = s6,
	// wg id y = s7). This does NOT match the kernel_code_properties bits
	// under the standard AMDHSA model (which would put kernarg at s[0:1]),
	// so we select the layout from the descriptor's original user_sgpr_count
	// instead: a count large enough to hold a 4-SGPR private segment buffer
	// plus the 2-SGPR kernarg pointer means the private segment buffer is
	// present and shifts kernarg to s[4:5]. Smaller counts (typical HIP
	// kernels) keep the private buffer off and kernarg at s[0:1]:
	//   with private buffer:  s[0:3]=priv buf, s[4:5]=kernarg, s6/s7=wg id x/y
	//   without:              s[0:1]=kernarg, s2/s3=wg id x/y
	//
	// TODO: harden this heuristic once more V5 kernels are available to
	// cross-check against.
	// The V5 kernel descriptor does not record the GPU generation; recover it
	// from the ELF e_flags (EF_AMDGPU_MACH) so the private-segment-buffer
	// heuristic below stays scoped to gfx8 (GCN3) and never perturbs the SGPR
	// layout of gfx9+/CDNA V5 kernels, which use main's default layout.
	meta.MachineVersionMajor = amdgpuMachToVersionMajor(machID)

	const privSegBufferSgprs = 4
	const kernargPtrSgprs = 2
	origUserSgpr := (meta.ComputePgmRsrc2 >> 1) & 0x1F
	usePrivateSegmentBuffer := meta.MachineVersionMajor == 8 &&
		origUserSgpr >= privSegBufferSgprs+kernargPtrSgprs

	meta.EnableSgprPrivateSegmentBuffer = usePrivateSegmentBuffer

	// For V5 code objects, always enable kernarg ptr if there are kernel arguments
	meta.EnableSgprKernargSegmentPtr = meta.KernargSegmentByteSize > 0

	// Disable features we don't support / that may have incorrect flags
	meta.EnableSgprDispatchPtr = false
	meta.EnableSgprQueuePtr = false
	meta.EnableSgprDispatchID = false
	meta.EnableSgprFlatScratchInit = false
	meta.EnableSgprPrivateSegmentSize = false

	// Fix compute_pgm_rsrc2: Some extern "C" kernels have incorrect
	// enable_sgpr_workgroup_id and enable_vgpr_workitem_id bits.
	// For V5 code objects, we ensure these are always enabled since
	// all HIP kernels use workgroup and work-item IDs.
	// Bit 1-5:  user_sgpr_count → private buffer (4, if present) + kernarg (2)
	// Bits 7-8: default to X and Y unless gfx942 supplies a Z layout.
	// Bit 9:    enable_sgpr_workgroup_id_z → leave as-is
	// Bit 11-12: enable_vgpr_workitem_id → force to at least 1 (X+Y)
	rsrc2 := meta.ComputePgmRsrc2
	// Clear bit 0 (enable_sgpr_private_segment_wave_byte_offset) — deprecated in V5
	rsrc2 &^= 1
	// Recompute user_sgpr_count to match the enabled user SGPRs so it stays
	// consistent with the layout the wavefront dispatcher builds.
	userSgpr := uint32(0)
	if usePrivateSegmentBuffer {
		userSgpr += privSegBufferSgprs
	}
	if meta.EnableSgprKernargSegmentPtr {
		userSgpr += kernargPtrSgprs
	}
	// Retain the SGPRs reserved for argument preloading. When starting at
	// byte zero the compatibility prologue reads the arguments itself, but
	// workgroup IDs still follow the reserved user registers.
	preload := binary.LittleEndian.Uint16(data[58:60])
	if isCDNAMachine(machID) && preload&0x7f != 0 {
		userSgpr = origUserSgpr
		// Only the kernarg pointer followed by preloaded registers has
		// a known user SGPR layout here. The size may come from a note.
		properties := binary.LittleEndian.Uint16(data[56:58])
		if machID == efAMDGPUMachGFX942 && properties&0x7f == 1<<3 &&
			uint32(preload&0x7f)+kernargPtrSgprs == origUserSgpr && origUserSgpr <= 16 {
			meta.KernargPreloadLength = uint8(preload & 0x7f)
			meta.KernargPreloadOffset = preload >> 7
		}
	}
	rsrc2 = (rsrc2 &^ (0x1F << 1)) | (userSgpr << 1)
	// When gfx942 explicitly requests Z, preserve the packed system
	// SGPR layout. Forcing Y inserts a register before Z for X/Z kernels.
	if !isCDNAMachine(machID) || rsrc2&(1<<9) == 0 {
		rsrc2 |= (1 << 7) | (1 << 8)
	}
	// Set enable_vgpr_workitem_id to at least 1 (enable X and Y)
	if (rsrc2>>11)&3 == 0 {
		rsrc2 = (rsrc2 &^ (3 << 11)) | (1 << 11)
	}
	meta.ComputePgmRsrc2 = rsrc2

	return meta
}

func parseV5Resources(meta *KernelCodeObjectMeta, data []byte, machID uint32) {
	// Keep legacy descriptor handling for other targets.
	resources := data[40:]
	if isCDNAMachine(machID) {
		resources = data[44:]
	}
	meta.ComputePgmRsrc3 = binary.LittleEndian.Uint32(resources)
	meta.ComputePgmRsrc1 = binary.LittleEndian.Uint32(resources[4:])
	meta.ComputePgmRsrc2 = binary.LittleEndian.Uint32(resources[8:])

	// Derive WIVgprCount and WFSgprCount from ComputePgmRsrc1.
	// These are "granulated" counts in the hardware register:
	//   bits 0-5: VGPR blocks of 8 on gfx942 (unified VGPR/AGPR), otherwise 4 here
	//   bits 6-9: granulated_wavefront_sgpr_count → actual = (value + 1) * 8
	// The resource allocator uses WIVgprCount/WFSgprCount for register
	// allocation; leaving them at 0 causes all wavefronts to share offset 0.
	granulatedVgpr := extractBits(meta.ComputePgmRsrc1, 0, 5)
	granulatedSgpr := extractBits(meta.ComputePgmRsrc1, 6, 9)
	meta.WIVgprCount = uint16((granulatedVgpr + 1) * 4)
	if isCDNAMachine(machID) {
		meta.WIVgprCount *= 2
	}
	meta.WFSgprCount = uint16((granulatedSgpr + 1) * 8)
}

// InstructionData returns the instruction binaries in the KernelCodeObject
func (o *KernelCodeObject) InstructionData() []byte {
	return o.Data
}

// AccumulatorOffset is the first AGPR relative to v0 on gfx942.
func (h *KernelCodeObjectMeta) AccumulatorOffset() int {
	return 4 * (1 + int(h.ComputePgmRsrc3&0x3f))
}

// WorkItemVgprCount returns the number of VGPRs used by each work-item
func (h *KernelCodeObjectMeta) WorkItemVgprCount() uint32 {
	return extractBits(h.ComputePgmRsrc1, 0, 5)
}

// WavefrontSgprCount returns the number of SGPRs used by each wavefront
func (h *KernelCodeObjectMeta) WavefrontSgprCount() uint32 {
	return extractBits(h.ComputePgmRsrc1, 6, 9)
}

// Priority returns the priority of the kernel
func (h *KernelCodeObjectMeta) Priority() uint32 {
	return extractBits(h.ComputePgmRsrc1, 10, 11)
}

// EnableSgprPrivateSegmentWaveByteOffset enable wavebyteoffset
func (h *KernelCodeObjectMeta) EnableSgprPrivateSegmentWaveByteOffset() bool {
	return extractBits(h.ComputePgmRsrc2, 0, 0) != 0
}

// UserSgprCount returns user sgpr
func (h *KernelCodeObjectMeta) UserSgprCount() uint32 {
	return extractBits(h.ComputePgmRsrc2, 1, 5)
}

// EnableSgprWorkGroupIDX enable idx
func (h *KernelCodeObjectMeta) EnableSgprWorkGroupIDX() bool {
	return extractBits(h.ComputePgmRsrc2, 7, 7) != 0
}

// EnableSgprWorkGroupIDY enable idy
func (h *KernelCodeObjectMeta) EnableSgprWorkGroupIDY() bool {
	return extractBits(h.ComputePgmRsrc2, 8, 8) != 0
}

// EnableSgprWorkGroupIDZ enable idz
func (h *KernelCodeObjectMeta) EnableSgprWorkGroupIDZ() bool {
	return extractBits(h.ComputePgmRsrc2, 9, 9) != 0
}

// EnableSgprWorkGroupInfo enable wg info
func (h *KernelCodeObjectMeta) EnableSgprWorkGroupInfo() bool {
	return extractBits(h.ComputePgmRsrc2, 10, 10) != 0
}

// EnableVgprWorkItemID checks if the setup of the work-item is enabled
func (h *KernelCodeObjectMeta) EnableVgprWorkItemID() uint32 {
	return extractBits(h.ComputePgmRsrc2, 11, 12)
}

// EnableExceptionAddressWatch enable exception address watch
func (h *KernelCodeObjectMeta) EnableExceptionAddressWatch() bool {
	return extractBits(h.ComputePgmRsrc2, 13, 13) != 0
}

// EnableExceptionMemoryViolation enable exception memory violation
func (h *KernelCodeObjectMeta) EnableExceptionMemoryViolation() bool {
	return extractBits(h.ComputePgmRsrc2, 14, 14) != 0
}

// GetEnableSgprPrivateSegmentBuffer returns if the private segment buffer
// information needs to be written into the SGPR
func (h *KernelCodeObjectMeta) GetEnableSgprPrivateSegmentBuffer() bool {
	return h.EnableSgprPrivateSegmentBuffer
}

// GetEnableSgprDispatchPtr returns if dispatch ptr is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprDispatchPtr() bool {
	return h.EnableSgprDispatchPtr
}

// GetEnableSgprQueuePtr returns if queue ptr is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprQueuePtr() bool {
	return h.EnableSgprQueuePtr
}

// GetEnableSgprKernargSegmentPtr returns if kernarg segment ptr is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprKernargSegmentPtr() bool {
	return h.EnableSgprKernargSegmentPtr
}

// GetEnableSgprDispatchID returns if dispatch ID is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprDispatchID() bool {
	return h.EnableSgprDispatchID
}

// GetEnableSgprFlatScratchInit returns if flat scratch init is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprFlatScratchInit() bool {
	return h.EnableSgprFlatScratchInit
}

// GetEnableSgprPrivateSegmentSize returns if private segment size is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprPrivateSegmentSize() bool {
	return h.EnableSgprPrivateSegmentSize
}

// GetEnableSgprGridWorkgroupCountX returns if grid workgroup count X is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprGridWorkgroupCountX() bool {
	return h.EnableSgprGridWorkgroupCountX
}

// GetEnableSgprGridWorkgroupCountY returns if grid workgroup count Y is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprGridWorkgroupCountY() bool {
	return h.EnableSgprGridWorkgroupCountY
}

// GetEnableSgprGridWorkgroupCountZ returns if grid workgroup count Z is enabled
func (h *KernelCodeObjectMeta) GetEnableSgprGridWorkgroupCountZ() bool {
	return h.EnableSgprGridWorkgroupCountZ
}

// Info prints the human readable information that is carried by the KernelCodeObjectMeta
func (h *KernelCodeObjectMeta) Info() string {
	s := "HSA Code Object:\n"
	s += fmt.Sprintf("\tVersion: %d.%d\n", h.CodeVersionMajor, h.CodeVersionMinor)
	s += fmt.Sprintf("\tMachine: %d.%d.%d\n", h.MachineVersionMajor, h.MachineVersionMinor, h.MachineVersionStepping)
	s += fmt.Sprintf("\tGranulated WI VGPR Count: %d\n", h.WIVgprCount)
	s += fmt.Sprintf("\tGranulated Wf SGPR Count: %d\n", h.WFSgprCount)
	s += fmt.Sprintf("\tGroup Segment Byte Size: %d\n", h.GroupSegmentByteSize)
	s += fmt.Sprintf("\tPrivate Segment Byte Size: %d\n", h.PrivateSegmentByteSize)
	s += fmt.Sprintf("\tKernarg Segment Byte Size: %d\n", h.KernargSegmentByteSize)
	s += fmt.Sprintf("\tRegisters:\n")
	s += fmt.Sprintf("\t\tEnable SGPR Private Segment Buffer: %t\n", h.EnableSgprPrivateSegmentBuffer)
	s += fmt.Sprintf("\t\tEnable SGPR Dispatch Ptr: %t\n", h.EnableSgprDispatchPtr)
	s += fmt.Sprintf("\t\tEnable SGPR Queue Ptr: %t\n", h.EnableSgprQueuePtr)
	s += fmt.Sprintf("\t\tEnable SGPR Kernarg Segment Ptr: %t\n", h.EnableSgprKernargSegmentPtr)
	s += fmt.Sprintf("\t\tEnable SGPR Dispatch ID: %t\n", h.EnableSgprDispatchID)
	s += fmt.Sprintf("\t\tEnable SGPR Flat Scratch Init: %t\n", h.EnableSgprFlatScratchInit)
	s += fmt.Sprintf("\t\tEnable SGPR Private Segment Size: %t\n", h.EnableSgprPrivateSegmentSize)
	s += fmt.Sprintf("\t\tEnable SGPR Work-Group Count (X, Y, Z): %t %t %t\n",
		h.EnableSgprGridWorkgroupCountX,
		h.EnableSgprGridWorkgroupCountY,
		h.EnableSgprGridWorkgroupCountZ)
	s += fmt.Sprintf("\t\tEnable SGPR Work-Group ID (X, Y, Z): %t %t %t\n",
		h.EnableSgprWorkGroupIDX(),
		h.EnableSgprWorkGroupIDY(),
		h.EnableSgprWorkGroupIDZ())
	s += fmt.Sprintf("\t\tEnable SGPR Work-Group Info: %t\n", h.EnableSgprWorkGroupInfo())
	s += fmt.Sprintf("\t\tEnable SGPR Private Segment Wave Byte Offset: %t\n", h.EnableSgprPrivateSegmentWaveByteOffset())

	s += fmt.Sprintf("\t\tEnable VGPR Work-Item ID X: %t\n", true)
	s += fmt.Sprintf("\t\tEnable VGPR Work-Item ID Y: %t\n", h.EnableVgprWorkItemID() > 0)
	s += fmt.Sprintf("\t\tEnable VGPR Work-Item ID Z: %t\n", h.EnableVgprWorkItemID() > 1)

	return s
}

func elfImageEnd(f *elf.File) uint64 {
	var end uint64
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Memsz == 0 {
			continue
		}
		if p.Vaddr+p.Memsz < p.Vaddr {
			return 0
		}
		end = max(end, p.Vaddr+p.Memsz)
	}
	return end
}
