package hipblaslt

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// A solution describes a particular hipBLASLt algorithm, not a recording
// of GPU memory. Each pointer slot in Args is empty until launch time.
type solution struct {
	depthU int // unroll depth of the selected Tensile kernel
	Parameters
	WorkspaceBytes    uint64 `json:"workspace_bytes"`
	SynchronizerBytes uint64 `json:"synchronizer_bytes"`
	StreamKFlagsBytes uint64 `json:"stream_k_flags_bytes"`
	launch
}

type launch struct {
	Kernel       string    `json:"kernel"`
	ObjectSHA256 string    `json:"object_sha256"`
	Grid         [3]uint32 `json:"grid"`
	Workgroup    [3]uint16 `json:"workgroup"`
	DynamicLDS   uint32    `json:"dynamic_lds"`
	Args         []byte    `json:"args"`
	Pointers     []pointer `json:"pointers"`
}

type pointer struct {
	Offset int    `json:"offset"`
	Buffer string `json:"buffer"`
}

//go:embed solutions.json.gz
var catalogData []byte

var catalog = sync.OnceValues(func() (map[Parameters]*solution, error) {
	z, err := gzip.NewReader(bytes.NewReader(catalogData))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	data, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	var image struct {
		Solutions []*solution `json:"solutions"`
	}
	if err = json.Unmarshal(data, &image); err != nil {
		return nil, err
	}
	lookup := make(map[Parameters]*solution, len(image.Solutions))
	for _, s := range image.Solutions {
		if lookup[s.Parameters] != nil {
			return nil, fmt.Errorf("duplicate hipBLASLt configuration %+v", s.Parameters)
		}
		if err = s.validate(); err != nil {
			return nil, fmt.Errorf("hipBLASLt solution %+v: %w", s.Parameters, err)
		}
		// The pinned TensileLite symbols encode MT{MacroTile0}x{MacroTile1}x{DepthU}.
		_, tile, ok := strings.Cut(s.Kernel, "_MT")
		var x, y int
		if _, err := fmt.Sscanf(tile, "%dx%dx%d_", &x, &y, &s.depthU); !ok || err != nil || min(x, y, s.depthU) <= 0 {
			return nil, fmt.Errorf("missing Tensile macro tile for %+v", s.Parameters)
		}
		lookup[s.Parameters] = s
	}
	return lookup, nil
})

func (l launch) validate() error {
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

func (l launch) arguments(buffers map[string]rt.Ptr) ([]byte, error) {
	args := bytes.Clone(l.Args)
	for _, p := range l.Pointers {
		b, ok := buffers[p.Buffer]
		if !ok || b == 0 || p.Offset < 0 || p.Offset > len(args)-8 {
			return nil, fmt.Errorf("invalid hipBLASLt relocation %+v", p)
		}
		if binary.LittleEndian.Uint64(args[p.Offset:]) != 0 {
			return nil, fmt.Errorf("expected empty pointer slot at %d", p.Offset)
		}
		binary.LittleEndian.PutUint64(args[p.Offset:], uint64(b))
	}
	return args, nil
}

func (l launch) code(dir string) (*insts.KernelCodeObject, error) {
	raw, err := os.ReadFile(filepath.Join(dir, l.ObjectSHA256+".co"))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != l.ObjectSHA256 {
		return nil, fmt.Errorf("wrong SHA256 for hipBLASLt object %s", l.ObjectSHA256)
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
	// The launch API supplies the bytes through batchOffsetB. The HSA
	// note rounds the segment to its alignment. Runtime zero-pads that tail.
	size := uint64(len(l.Args))
	if a := co.KernargSegmentAlign; a > 0 {
		size = (size + a - 1) &^ (a - 1)
	}
	if size != co.KernargSegmentByteSize {
		return nil, fmt.Errorf("kernarg size %d differs from descriptor %d", len(l.Args), co.KernargSegmentByteSize)
	}
	if uint64(co.GroupSegmentByteSize)+uint64(l.DynamicLDS) > 65536 {
		return nil, fmt.Errorf("group segment exceeds 64 KiB")
	}
	co.GroupSegmentByteSize += l.DynamicLDS
	return co, nil
}
