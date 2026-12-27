package calibration

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

const (
	waveABI       = "wave-clock-v1"
	gpuWaveLog    = "gpu-coarse"
	legacyWaveLog = "cpu-fine-grained-kernarg"
)

var (
	waveDigest  = regexp.MustCompile("^[a-f0-9]{64}$")
	waveStorage = regexp.MustCompile("^(cpu|gpu)-(coarse|fine)(-kernarg)?(-extended)?$")
)

// The complete replay state is checkpointed. No file or ELF handles survive
// initialization, and a restore never re-reads a mutable archive.
type waveReplay struct {
	Arch     string
	Images   map[string]waveImage
	Launches []waveLaunch
	Next     int
	Spans    []waveSpan
	Pending  map[int]waveBuffer
}

type waveImage struct {
	Code          insts.CodeObjectValue
	ReadOnly      insts.ReplayReadOnly
	CopySize      uint64
	OriginalSize  uint64
	TrailerOffset uint64
	Source        string
	LogStorage    string
}

type waveLaunch struct {
	Kernel     string   `json:"kernel_symbol"`
	Source     string   `json:"source_sha256"`
	Object     string   `json:"object_sha256"`
	Storage    string   `json:"kernarg_storage"`
	LogStorage string   `json:"wave_log_storage,omitempty"`
	Grid       []uint32 `json:"grid"`
	Group      []uint16 `json:"workgroup"`
	Private    uint32   `json:"private_segment_size"`
	Local      uint32   `json:"group_segment_size"`
}

type waveObject struct {
	ABI           string     `json:"abi"`
	Arch          string     `json:"arch"`
	Kernel        string     `json:"kernel"`
	Symbol        string     `json:"symbol"`
	Descriptor    uint64     `json:"descriptor"`
	Source        string     `json:"source_sha256"`
	Generator     string     `json:"generator"`
	Object        string     `json:"sha256"`
	OriginalSize  uint64     `json:"original_size"`
	CopySize      uint64     `json:"copy_size"`
	TrailerOffset uint64     `json:"trailer_offset"`
	KernargSize   uint64     `json:"kernarg_size"`
	Alignment     uint64     `json:"alignment"`
	Preload       uint64     `json:"preload_bytes"`
	Storage       string     `json:"wave_log_storage"`
	Constants     [][]uint64 `json:"constant_ranges"`
	Exits         int        `json:"exits"`
}

func decodeClockJSON(data []byte, target any, required ...string) error {
	// A missing or null integer field must never be read as a legitimate
	// zero (e.g. for a kernel without arguments).
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// Only a missing field can identify a legacy launch. Explicit null
	// and empty strings must not silently opt in to CPU placement.
	if v := string(fields["wave_log_storage"]); v == "null" || v == `""` {
		return fmt.Errorf("invalid wave_log_storage")
	}
	for _, key := range required {
		if fields[key] == nil || string(fields[key]) == "null" {
			return fmt.Errorf("missing %s", key)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// Validate all object identities and layouts before accepting any launches.
func (r *waveReplay) load(path, arch string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m struct {
		ABI      string            `json:"abi"`
		Arch     string            `json:"arch"`
		Objects  string            `json:"objects"`
		Launches []json.RawMessage `json:"launches"`
	}
	if err := decodeClockJSON(data, &m); err != nil {
		return err
	}
	if m.ABI != waveABI || (arch != "gfx942" && arch != "gfx950") || m.Arch != arch ||
		m.Objects == "" || len(m.Launches) == 0 {
		return fmt.Errorf("expected a non-empty %s manifest for %s with an objects directory", waveABI, arch)
	}
	if !filepath.IsAbs(m.Objects) {
		m.Objects = filepath.Join(filepath.Dir(path), m.Objects)
	}
	replay := waveReplay{Arch: arch, Images: make(map[string]waveImage)}
	for i, row := range m.Launches {
		if err := replay.addLaunch(row, m.Objects); err != nil {
			return fmt.Errorf("wave clock launch %d: %w", i+1, err)
		}
	}
	replay.Spans = make([]waveSpan, len(replay.Launches))
	replay.Pending = make(map[int]waveBuffer)
	*r = replay
	return nil
}

func (r *waveReplay) addLaunch(data []byte, dir string) error {
	var l waveLaunch
	if err := decodeClockJSON(data, &l, "private_segment_size", "group_segment_size"); err != nil {
		return err
	}
	if !waveDigest.MatchString(l.Object) || !waveDigest.MatchString(l.Source) ||
		!waveStorage.MatchString(l.Storage) || l.Kernel == "" {
		return fmt.Errorf("invalid SHA-256, kernel symbol or kernarg storage")
	}
	if _, _, err := l.layout(); err != nil {
		return err
	}
	image, ok := r.Images[l.Object]
	if !ok {
		var err error
		image, err = loadWaveImage(dir, r.Arch, l.Object)
		if err != nil {
			return fmt.Errorf("image %s: %w", l.Object, err)
		}
		r.Images[l.Object] = image
	}
	// Legacy launches predate the placement column. Their object still
	// explicitly identifies a CPU log. Validate cache hits too.
	if !((l.LogStorage == "" && image.LogStorage == legacyWaveLog) ||
		(l.LogStorage == gpuWaveLog && image.LogStorage == gpuWaveLog)) {
		return fmt.Errorf("wave_log_storage mismatch for %s", l.Kernel)
	}
	if len(r.Launches) > 0 && r.Launches[0].LogStorage != l.LogStorage {
		return fmt.Errorf("mixed wave log storage placements")
	}
	if image.Source != l.Source || image.Code.Symbol.Name != l.Kernel {
		return fmt.Errorf("manifest source or symbol mismatch for %s (archive %s, %s)",
			l.Kernel, image.Code.Symbol.Name, image.Source)
	}
	if image.Code.Meta.PrivateSegmentByteSize != l.Private || l.Private != 0 ||
		image.Code.Meta.GroupSegmentByteSize > l.Local {
		return fmt.Errorf("incompatible group or unsupported private segment for %s", l.Kernel)
	}
	r.Launches = append(r.Launches, l)
	return nil
}

func loadWaveImage(dir, arch, digest string) (waveImage, error) {
	base := filepath.Join(dir, digest)
	data, err := os.ReadFile(base + ".json")
	if err != nil {
		return waveImage{}, err
	}
	var m waveObject
	if err := decodeClockJSON(data, &m, "original_size", "copy_size", "trailer_offset", "preload_bytes"); err != nil {
		return waveImage{}, err
	}
	if err := m.validate(dir, arch, digest); err != nil {
		return waveImage{}, err
	}
	raw, err := os.ReadFile(base + ".hsaco")
	if err != nil {
		return waveImage{}, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
		return waveImage{}, fmt.Errorf("HSACO SHA-256 mismatch")
	}
	co, readOnly, err := loadClockArchive(raw, arch, m.Kernel, m.Constants)
	if err != nil {
		return waveImage{}, err
	}
	if len(m.Constants) != 0 && readOnly.Descriptor != m.Descriptor {
		return waveImage{}, fmt.Errorf("linked descriptor address differs from archive")
	}
	var preload uint64
	if co.KernargPreloadLength != 0 {
		preload = insts.KernargPrologueBytes
	}
	if co.KernargSegmentByteSize != m.KernargSize || co.KernargSegmentAlign != m.Alignment ||
		preload != m.Preload || 4*(uint64(co.KernargPreloadLength)+uint64(co.KernargPreloadOffset)) > m.CopySize {
		return waveImage{}, fmt.Errorf("ELF and archive kernarg layouts differ")
	}
	return waveImage{Code: insts.CodeObjectSnapshot(co), Source: m.Source, ReadOnly: readOnly,
		LogStorage: m.Storage,
		CopySize:   m.CopySize, OriginalSize: m.OriginalSize, TrailerOffset: m.TrailerOffset}, nil
}

func (m waveObject) validate(dir, arch, digest string) error {
	if m.ABI != waveABI || m.Arch != arch || m.Object != digest || !waveDigest.MatchString(m.Generator) ||
		!waveDigest.MatchString(m.Source) || m.Kernel == "" || m.Symbol != m.Kernel+".kd" ||
		m.Descriptor == 0 || (m.Storage != legacyWaveLog && m.Storage != gpuWaveLog) || m.Exits <= 0 ||
		m.Alignment < 16 || m.Alignment > 4096 || m.Alignment&(m.Alignment-1) != 0 ||
		m.OriginalSize > math.MaxUint32 || m.CopySize > m.OriginalSize ||
		m.TrailerOffset != (m.OriginalSize+15)&^15 || m.KernargSize != m.TrailerOffset+32 {
		return fmt.Errorf("inconsistent wave clock metadata")
	}
	key := fmt.Sprintf("%s-%d-%s.idx", m.Source, m.Descriptor, m.Generator)
	index, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		return err
	}
	expected := fmt.Sprintf("%s %d %s %s %s %d %d %d %d %d %s",
		m.Source, m.Descriptor, m.Arch, m.Generator, m.Object, m.CopySize,
		m.OriginalSize, m.TrailerOffset, m.KernargSize, m.Alignment, m.Symbol)
	for _, pair := range m.Constants {
		if len(pair) != 2 {
			return fmt.Errorf("invalid constant range for %s", m.Kernel)
		}
		expected += fmt.Sprintf(" %d %d", pair[0], pair[1])
	}
	if strings.Join(strings.Fields(string(index)), " ") != expected {
		return fmt.Errorf("archive index %s differs from metadata", key)
	}
	return nil
}

func loadClockArchive(
	raw []byte, arch, name string, ranges [][]uint64,
) (*insts.KernelCodeObject, insts.ReplayReadOnly, error) {
	image, err := insts.LoadCDNAImage(raw, arch, name, ranges)
	if err != nil {
		return nil, insts.ReplayReadOnly{}, err
	}
	co := image.Code
	if err := checkReplayRegisters(co.KernelCodeObjectMeta, image.Descriptor, co.Symbol.Size); err != nil {
		return nil, insts.ReplayReadOnly{}, err
	}
	return co, image.ReadOnly, nil
}

func initializeClockImage(d insts.ReplayReadOnly, code, original *insts.KernelCodeObject) error {
	// wave-clock-v1 inserts a 256-byte probe before the original body.
	// The entry moves even when the preload prologue precedes the probe.
	const probeBytes = 256
	if len(d.Symbols) == 0 || original.Symbol.Value < probeBytes || original.Symbol.Value-probeBytes != code.Symbol.Value {
		return fmt.Errorf("unsupported source image with linked data")
	}
	return d.Initialize(code, original)
}

func checkReplayRegisters(meta *insts.KernelCodeObjectMeta, desc []byte, codeSize uint64) error {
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
		if codeSize <= insts.KernargPrologueBytes || uint64(offset+uint16(length))*4 > meta.KernargSegmentByteSize {
			return fmt.Errorf("invalid kernarg preload")
		}
		// Preserve explicit gfx950 requests for these validated images too.
		meta.KernargPreloadLength, meta.KernargPreloadOffset = length, offset
	}
	return nil
}
