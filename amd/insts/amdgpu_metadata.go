package insts

import (
	"debug/elf"
	"encoding/binary"
	"strings"

	"github.com/vmihailenco/msgpack/v5"
)

// NT_AMDGPU_METADATA contains the AMDHSA metadata map encoded as MessagePack.
const amdGPUMetadataNote = 32

type amdGPUKernelMetadata struct {
	// Name is .name, the source name of the kernel, and Symbol is .symbol,
	// the ELF symbol of its kernel descriptor: "<kernel>.kd". The two can
	// differ.
	Name          string `msgpack:".name"`
	Symbol        string `msgpack:".symbol"`
	SGPR          uint16 `msgpack:".sgpr_count"`
	VGPR          uint16 `msgpack:".vgpr_count"`
	WavefrontSize uint16 `msgpack:".wavefront_size"`
	KernargSize   uint32 `msgpack:".kernarg_segment_size"`
	// KernargAlign is .kernarg_segment_align: the alignment of the kernarg
	// segment in bytes, a power of two.
	KernargAlign uint64 `msgpack:".kernarg_segment_align"`
}

// describes reports whether a kernel's metadata is that of the kernel whose
// entry symbol is name: its .symbol is the kernel's descriptor symbol, or,
// in a note that omits .symbol, its .name is the kernel's name.
func (k amdGPUKernelMetadata) describes(name string) bool {
	if k.Symbol != "" {
		return k.Symbol == name+".kd"
	}

	return k.Name == name
}

type amdGPUCodeObjectMetadata struct {
	Target  string                 `msgpack:"amdhsa.target"`
	Kernels []amdGPUKernelMetadata `msgpack:"amdhsa.kernels"`
}

const efAMDGPUMachGFX942 = 0x4c
const efAMDGPUMachGFX950 = 0x4f

func isCDNAMachine(id uint32) bool { return id == efAMDGPUMachGFX942 || id == efAMDGPUMachGFX950 }

// Look up the target before decoding the descriptor. The open-ELF API
// does not expose e_flags, but its HSA note still identifies gfx942.
func kernelMetadataNote(name string, file *elf.File, machID uint32) (amdGPUKernelMetadata, uint32) {
	kernel, target := findKernelMetadata(name, file)
	target, _, _ = strings.Cut(target, ":")
	if machID == 0 && strings.HasSuffix(target, "-gfx950") {
		machID = efAMDGPUMachGFX950
	} else if machID == 0 && strings.HasSuffix(target, "-gfx942") {
		machID = efAMDGPUMachGFX942
	}
	return kernel, machID
}

// Keep the original target string for callers checking it against e_flags.
func findKernelMetadata(name string, file *elf.File) (amdGPUKernelMetadata, string) {
	if file.Machine != elf.EM_AMDGPU || file.Type != elf.ET_DYN {
		return amdGPUKernelMetadata{}, ""
	}
	for _, section := range file.Sections {
		if section.Type != elf.SHT_NOTE {
			continue
		}

		data, err := section.Data()
		if err != nil {
			continue
		}

		// A section can hold several metadata records, as a linked image
		// does; the kernel may be described in any of them.
		for _, note := range amdGPUCodeObjectMetadataInNotes(data, file.ByteOrder) {
			for _, kernel := range note.Kernels {
				if kernel.describes(name) {
					return kernel, note.Target
				}
			}
		}
	}
	return amdGPUKernelMetadata{}, ""
}

// applyAMDGPUNotes uses HSA alignment on all targets and the resource
// counts on gfx942, where linked images can omit assembler symbols.
func applyAMDGPUNotes(meta *KernelCodeObjectMeta, kernel amdGPUKernelMetadata, machID uint32) {
	if align := kernel.KernargAlign; align != 0 && align&(align-1) == 0 {
		meta.KernargSegmentAlign = align
	}
	if isCDNAMachine(machID) {
		applyKernargSize(meta, kernel)
		applyAMDGPUMetadataCounts(meta, kernel)
	}
}

// amdGPUCodeObjectMetadataInNotes decodes every AMDGPU metadata record of a
// note section, in order.
func amdGPUCodeObjectMetadataInNotes(data []byte, order binary.ByteOrder) []amdGPUCodeObjectMetadata {
	var records []amdGPUCodeObjectMetadata
	for len(data) >= 12 {
		// An ELF note is three uint32 fields followed by the name and
		// descriptor, each padded to a four-byte boundary.
		nameSize := uint64(order.Uint32(data))
		descSize := uint64(order.Uint32(data[4:]))
		noteType := order.Uint32(data[8:])
		data = data[12:]
		descStart := (nameSize + 3) &^ 3
		paddedDescSize := (descSize + 3) &^ 3
		nextNote := descStart + paddedDescSize
		if nextNote > uint64(len(data)) {
			break
		}
		if noteType == amdGPUMetadataNote && string(data[:nameSize]) == "AMDGPU\x00" {
			descriptor := data[descStart : descStart+descSize]
			var metadata amdGPUCodeObjectMetadata
			if err := msgpack.Unmarshal(descriptor, &metadata); err == nil {
				records = append(records, metadata)
			}
		}
		data = data[nextNote:]
	}

	return records
}

func applyAMDGPUMetadataCounts(meta *KernelCodeObjectMeta, kernel amdGPUKernelMetadata) {
	// The note's SGPR total already includes reserved registers such as VCC,
	// unlike the assembler's numbered_sgpr symbol. Only round for allocation.
	sgprs := (uint32(kernel.SGPR) + 7) &^ 7
	vgprs := (uint32(kernel.VGPR) + 3) &^ 3
	if sgprs <= 128 {
		meta.WFSgprCount = max(meta.WFSgprCount, uint16(sgprs))
	}
	if vgprs <= 512 {
		meta.WIVgprCount = max(meta.WIVgprCount, uint16(vgprs))
	}
}

func applyKernargSize(meta *KernelCodeObjectMeta, kernel amdGPUKernelMetadata) {
	// Some linked Tensile images declare the argument block
	// only in the HSA note, leaving the descriptor size zero.
	if meta.KernargSegmentByteSize == 0 && kernel.KernargSize != 0 {
		meta.KernargSegmentByteSize = uint64(kernel.KernargSize)
		meta.EnableSgprKernargSegmentPtr = true
		if meta.UserSgprCount() < 2 {
			meta.ComputePgmRsrc2 = (meta.ComputePgmRsrc2 &^ 0x3e) | 4
		}
	}
}
