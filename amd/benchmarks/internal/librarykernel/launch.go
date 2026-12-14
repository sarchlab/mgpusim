// Package librarykernel binds selected gfx942 library kernels to simulated buffers.
package librarykernel

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// Launch stores scalar arguments and relocations for a single dispatch.
type Launch struct {
	Kernel       string    `json:"kernel"`
	ObjectSHA256 string    `json:"object_sha256"`
	Grid         [3]uint32 `json:"grid"`
	Workgroup    [3]uint16 `json:"workgroup"`
	DynamicLDS   uint32    `json:"dynamic_lds"`
	Args         []byte    `json:"args"`
	Pointers     []Pointer `json:"pointers"`
}

type Pointer struct {
	Offset int    `json:"offset"`
	Buffer string `json:"buffer"`
	Addend uint64 `json:"addend,omitempty"`
}

func (l Launch) Validate() error {
	hash, err := hex.DecodeString(l.ObjectSHA256)
	if err != nil || len(hash) != sha256.Size || l.Kernel == "" || len(l.Pointers) == 0 {
		return fmt.Errorf("invalid object, symbol or pointer list")
	}
	threads := uint64(1)
	for i, w := range l.Workgroup {
		if w == 0 || l.Grid[i] == 0 || l.Grid[i]%uint32(w) != 0 {
			return fmt.Errorf("invalid grid %v or workgroup %v", l.Grid, l.Workgroup)
		}
		threads *= uint64(w)
	}
	if threads > 1024 {
		return fmt.Errorf("workgroup exceeds 1024 threads")
	}
	return nil
}

func (l Launch) Arguments(buffers map[string]rt.Ptr) ([]byte, error) {
	args := bytes.Clone(l.Args)
	for _, p := range l.Pointers {
		b, ok := buffers[p.Buffer]
		if !ok || b == 0 || p.Addend > ^uint64(b) || p.Offset < 0 || p.Offset > len(args)-8 {
			return nil, fmt.Errorf("invalid library relocation %+v", p)
		}
		if binary.LittleEndian.Uint64(args[p.Offset:]) != 0 {
			return nil, fmt.Errorf("expected empty pointer slot at %d", p.Offset)
		}
		binary.LittleEndian.PutUint64(args[p.Offset:], uint64(b)+p.Addend)
	}
	return args, nil
}

func (l Launch) Code(dir string) (*insts.KernelCodeObject, error) {
	raw, err := os.ReadFile(filepath.Join(dir, l.ObjectSHA256+".co"))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != l.ObjectSHA256 {
		return nil, fmt.Errorf("wrong SHA256 for library object %s", l.ObjectSHA256)
	}
	image, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	// ELF64 e_flags & EF_AMDGPU_MACH.
	if image.Machine != elf.EM_AMDGPU || image.Class != elf.ELFCLASS64 || raw[0x30] != 0x4c {
		return nil, fmt.Errorf("expected gfx942 AMDGPU code object")
	}
	syms, err := image.Symbols()
	if err != nil {
		return nil, fmt.Errorf("gfx942 object symbols: %w", err)
	}
	var entry, descriptor bool
	for _, sym := range syms {
		entry = entry || sym.Name == l.Kernel && elf.ST_TYPE(sym.Info) == elf.STT_FUNC
		descriptor = descriptor || sym.Name == l.Kernel+".kd" && sym.Size == 64
	}
	if !entry || !descriptor {
		return nil, fmt.Errorf("missing entry or descriptor for %q", l.Kernel)
	}
	co := insts.LoadKernelCodeObjectFromBytes(raw, l.Kernel)
	// Tensile supplies bytes through the last explicit argument. The HSA
	// note rounds the segment to its alignment. Runtime zero-pads that tail.
	size := uint64(len(l.Args))
	if a := co.KernargSegmentAlign; a > 0 {
		size = (size + a - 1) &^ (a - 1)
	}
	if size != co.KernargSegmentByteSize && uint64(len(l.Args)) != co.KernargSegmentByteSize {
		return nil, fmt.Errorf("kernarg size %d differs from descriptor %d", len(l.Args), co.KernargSegmentByteSize)
	}
	if uint64(co.GroupSegmentByteSize)+uint64(l.DynamicLDS) > 65536 {
		return nil, fmt.Errorf("group segment exceeds 64 KiB")
	}
	co.GroupSegmentByteSize += l.DynamicLDS
	return co, nil
}

// AddImplicitDimensions appends the 256-byte gfx942 implicit argument
// segment for kernels with hidden_block_count_x at the next 8-byte boundary.
func (l *Launch) AddImplicitDimensions() error {
	if err := l.Validate(); err != nil {
		return err
	}
	offset := (len(l.Args) + 7) &^ 7
	args := make([]byte, offset+256)
	copy(args, l.Args)
	dims := benchmarks.NewGFX942LaunchDimensions(l.Grid, l.Workgroup)
	if _, err := binary.Encode(args[offset:], binary.LittleEndian, dims); err != nil {
		return err
	}
	n := uint16(1)
	if l.Grid[1] > 1 {
		n = 2
	}
	if l.Grid[2] > 1 {
		n = 3
	}
	binary.LittleEndian.PutUint16(args[offset+64:], n)
	l.Args = args
	return nil
}
