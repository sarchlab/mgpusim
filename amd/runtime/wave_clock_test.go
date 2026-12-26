package runtime

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/vmihailenco/msgpack/v5"
)

// Build only the parts of a linked image consumed by the loader. The
// submission tests inject pairs at completion rather than executing this
// fixture. No ROCm tools, downloads, or binary artifacts are needed.
func clockELF(t *testing.T, mach uint32, waveSize, align int, target ...string) []byte {
	t.Helper()
	var raw bytes.Buffer
	put := func(v any) {
		if err := binary.Write(&raw, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	names := "\x00.shstrtab\x00.dynsym\x00.rodata\x00.text\x00.note\x00probe\x00probe.kd\x00"
	at := func(s string) uint32 { return uint32(strings.Index(names, s)) }
	metadata := map[string]any{
		"amdhsa.kernels": []map[string]any{{".name": "probe", ".symbol": "probe.kd",
			".kernarg_segment_size": 48, ".kernarg_segment_align": align,
			".wavefront_size": waveSize, ".sgpr_count": 48, ".vgpr_count": 8}},
	}
	if len(target) > 0 {
		metadata["amdhsa.target"] = target[0]
	}
	md, err := msgpack.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	note := make([]byte, 20+(len(md)+3)&^3)
	binary.LittleEndian.PutUint32(note, 7)
	binary.LittleEndian.PutUint32(note[4:], uint32(len(md)))
	binary.LittleEndian.PutUint32(note[8:], 32)
	copy(note[12:], "AMDGPU")
	copy(note[20:], md)

	put(elf.Header64{Ident: [16]byte{0x7f, 'E', 'L', 'F', 2, 1, 1}, Type: uint16(elf.ET_DYN),
		Machine: uint16(elf.EM_AMDGPU), Version: 1, Flags: mach, Ehsize: 64, Shoff: 64,
		Shentsize: 64, Shnum: 6, Shstrndx: 1})
	put([]elf.Section64{
		{},
		{Name: at(".shstrtab"), Type: uint32(elf.SHT_STRTAB), Off: 448, Size: uint64(len(names))},
		{Name: at(".dynsym"), Type: uint32(elf.SHT_DYNSYM), Off: 512, Size: 72, Link: 1, Entsize: 24},
		{Name: at(".rodata"), Type: uint32(elf.SHT_PROGBITS), Off: 584, Addr: 1024, Size: 64},
		{Name: at(".text"), Type: uint32(elf.SHT_PROGBITS), Off: 648, Addr: 1280, Size: 268},
		{Name: at(".note"), Type: uint32(elf.SHT_NOTE), Off: 916, Size: uint64(len(note))},
	})
	raw.WriteString(names)
	put(make([]byte, 512-raw.Len()))
	put([]elf.Sym64{
		{},
		{Name: at("probe"), Info: 0x12, Shndx: 4, Value: 1280, Size: 268},
		{Name: at("probe.kd"), Info: 0x11, Shndx: 3, Value: 1024, Size: 64},
	})
	var desc [64]byte
	binary.LittleEndian.PutUint32(desc[:], 8)
	binary.LittleEndian.PutUint32(desc[8:], 48)
	binary.LittleEndian.PutUint64(desc[16:], 256)
	binary.LittleEndian.PutUint32(desc[52:], 0x1388)
	binary.LittleEndian.PutUint16(desc[56:], 8)
	binary.LittleEndian.PutUint16(desc[58:], 2)
	put(desc)
	put([256]byte{})
	put([3]uint32{0xc0940100, 0, 0xbf810000})
	put(note)
	return raw.Bytes()
}

func makeClockArchive(t *testing.T, dir string) (string, *insts.KernelCodeObject) {
	t.Helper()
	return makeClockImageArchive(t, dir, clockELF(t, 0x4c, 64, 16))
}

func makeClockImageArchive(t *testing.T, dir string, raw []byte) (string, *insts.KernelCodeObject) {
	t.Helper()
	original := clockSource()
	return writeClockArchive(t, dir, raw, original, nil, "gfx942", legacyWaveLog), original
}

func clockSource() *insts.KernelCodeObject {
	return &insts.KernelCodeObject{
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			GroupSegmentByteSize: 8, KernargSegmentByteSize: 12, KernargPreloadLength: 2},
		Data: []byte{0, 0, 0x81, 0xbf}, Symbol: &elf.Symbol{Name: "probe"},
		SourceSHA256: sha256.Sum256([]byte("source")), Version: insts.CodeObjectV5,
	}
}

func writeClockArchive(
	t *testing.T, dir string, raw []byte, original *insts.KernelCodeObject, ranges [][]uint64,
	arch, storage string,
) string {
	t.Helper()
	m := waveObject{
		ABI: waveABI, Arch: arch, Object: fmt.Sprintf("%x", sha256.Sum256(raw)),
		Source: fmt.Sprintf("%x", original.SourceSHA256), Generator: strings.Repeat("a", 64),
		Kernel: "probe", Symbol: "probe.kd", Descriptor: 1024, OriginalSize: 12, CopySize: 12,
		Alignment: 16, TrailerOffset: 16, KernargSize: 48, Preload: 256, Exits: 1,
		Storage: storage, Constants: ranges,
	}
	index := fmt.Appendf(nil, "%s 1024 %s %s %s 12 12 16 48 16 probe.kd", m.Source, arch, m.Generator, m.Object)
	for _, pair := range ranges {
		index = fmt.Appendf(index, " %d %d", pair[0], pair[1])
	}
	files := map[string][]byte{
		m.Object + ".hsaco":                        raw,
		m.Source + "-1024-" + m.Generator + ".idx": append(index, '\n'),
	}
	l := waveLaunch{Kernel: "probe", Source: m.Source, Object: m.Object, Grid: []uint32{32, 16, 1},
		Group: []uint16{8, 16, 1}, Local: 40, Storage: "cpu-fine-kernarg"}
	if storage != legacyWaveLog {
		l.LogStorage = storage
	}
	second := l
	second.Storage = "gpu-coarse"
	for name, value := range map[string]any{
		m.Object + ".json": m,
		"run.json": map[string]any{
			"abi": waveABI, "arch": arch, "objects": ".", "launches": []waveLaunch{l, second},
		},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = data
	}
	for key, data := range files {
		if err := os.WriteFile(filepath.Join(dir, key), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "run.json")
}

func TestWaveClockReplay(t *testing.T) {
	for _, tc := range []struct {
		arch, storage string
		mach          uint32
	}{
		{"gfx942", legacyWaveLog, 0x4c},
		{"gfx942", gpuWaveLog, 0x4c},
		{"gfx950", gpuWaveLog, 0x4f},
	} {
		t.Run(tc.arch+"/"+tc.storage, func(t *testing.T) {
			original := clockSource()
			raw := clockELF(t, tc.mach, 64, 16)
			path := writeClockArchive(t, t.TempDir(), raw, original, nil, tc.arch, tc.storage)
			checkClockReplay(t, path, tc.arch, tc.storage, original)
		})
	}
}

func checkClockReplay(t *testing.T, path, arch, storage string, original *insts.KernelCodeObject) {
	t.Helper()
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.AQLSlots = 64; s.AQLHost = true })
	r := f.r
	r.SelectGPU(f.ctx, 2) // The queue still dispatches on GPU 1.
	if err := r.EnableWaveClock(path, arch); err != nil {
		t.Fatal(err)
	}
	if !r.NextWaveClockSource([]byte("source")) || r.NextWaveClockSource([]byte("different")) {
		t.Fatal("source match must use the archive identity")
	}
	var samples []WaveClockSample
	r.SetWaveClockObserver(func(row WaveClockSample) { samples = append(samples, row) })
	grid, group := [3]uint32{32, 16, 1}, [3]uint16{8, 16, 1}
	args := struct {
		A      uint32
		Local  LocalPtr
		Hidden uint32
	}{123, 32, 456}
	shared := *original
	meta := *original.KernelCodeObjectMeta
	meta.KernelCodeEntryByteOffset = 256
	shared.KernelCodeObjectMeta = &meta
	shared.Data = append(make([]byte, 256), original.Data...)
	r.EnqueueLaunchKernelWithSharedImage(f.q, &shared, grid, group, &args,
		kernels.FenceScopeSystem, kernels.FenceScopeAgent)
	r.EnqueueLaunchKernelWithFenceScopes(f.q, original, grid, group, &args,
		kernels.FenceScopeSystem, kernels.FenceScopeAgent)
	if args.Local != 32 {
		t.Fatal("mutated source arguments")
	}
	roundTripClock(t, r)
	var launches []Command
	for cmd, ok := r.TakeCommand(f.q); ok; cmd, ok = r.TakeCommand(f.q) {
		if cmd.Kind == CopyH2D {
			r.writeBytes(f.ctx, cmd.Dst, r.readBytes(f.ctx, cmd.Src, uint64(cmd.ByteSize)))
			r.CompleteCommand(f.q, cmd, 0)
			continue
		}
		verifyClockLaunch(t, f, cmd, len(launches), storage == gpuWaveLog)
		launches = append(launches, cmd)
	}
	if len(launches) != 2 || launches[0].ClockOutput == launches[1].ClockOutput {
		t.Fatalf("expected two distinct launch buffers, got %d launches", len(launches))
	}
	completeClockLaunches(t, f, launches)
	if r.NextWaveClockSource([]byte("source")) || len(samples) != 16 ||
		samples[1] != (WaveClockSample{Ordinal: 2, Wave: 1, BeginTick: 24, EndTick: 31}) ||
		samples[15] != (WaveClockSample{Ordinal: 1, X: 3, Wave: 1, BeginTick: 12, EndTick: 24}) {
		t.Fatalf("unexpected samples after out-of-order completion: %v", samples)
	}
	checkClockReport(t, r)
}

func completeClockLaunches(t *testing.T, f *pageFixture, launches []Command) {
	t.Helper()
	r := f.r
	for i := 1; i >= 0; i-- {
		if _, err := r.WaveClockReport(); err == nil {
			t.Fatal("published an incomplete run")
		}
		var logs [8][2]uint64
		for j := range logs {
			logs[j] = [2]uint64{24, 24}
		}
		logs[7][0], logs[1][1] = 12, 30+uint64(i)
		out := launches[i].ClockOutput
		if !bytes.Equal(r.readBytes(out.Context, out.Address, uint64(out.ByteSize)), make([]byte, out.ByteSize)) {
			t.Fatal("nonzero wave records at dispatch")
		}
		encoded, err := binary.Append(nil, binary.LittleEndian, logs)
		if err != nil {
			t.Fatal(err)
		}
		r.writeBytes(out.Context, out.Address, encoded)
		r.CompleteCommand(f.q, launches[i], 0)
		if r.FreeMemory(out.Context, out.Address) == nil {
			t.Fatal("completed launch left a live wave log")
		}
	}
	if _, err := r.WaveClockReport(); err == nil {
		t.Fatal("published before final host verification")
	}
	r.EndSimulationTrace(nil)
}

func roundTripClock(t *testing.T, r *Runtime) {
	t.Helper()
	var checkpoint bytes.Buffer
	if err := r.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
}

func checkClockReport(t *testing.T, r *Runtime) {
	t.Helper()
	data, err := r.WaveClockReport()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Launches []struct {
			Ordinal  int    `json:"ordinal"`
			Duration uint64 `json:"duration_ns"`
			Object   string `json:"object_sha256"`
			Storage  string `json:"wave_log_storage"`
		} `json:"launches"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Launches) != 2 {
		t.Fatalf("%s: %v", data, err)
	}
	for i, row := range result.Launches {
		if row.Ordinal != i+1 || row.Duration != 180+uint64(i)*10 || row.Object != r.state.Clock.Launches[i].Object ||
			row.Storage != r.state.Clock.Launches[i].LogStorage {
			t.Errorf("wrong result %s", data)
		}
	}
}

func verifyClockLaunch(t *testing.T, f *pageFixture, c Command, i int, gpu bool) {
	t.Helper()
	p := c.Packets[0]
	var owner uint64
	if gpu {
		owner = 1
	}
	if c.ClockOrdinal != i+1 || c.ClockOutput.ByteSize != 128 || p.Packet.GroupSegmentSize != 40 ||
		p.Packet.Header != kernels.OrderedDispatchHeader(kernels.FenceScopeSystem, kernels.FenceScopeAgent) ||
		p.Preload.Dwords != 2 || len(c.Code.Data) != 268 || c.ClockOutput.GPU != gpu ||
		f.page(c.ClockOutput.Address).DeviceID != owner {
		t.Fatalf("bad launch metadata for launch %d", i+1)
	}
	ptr := Ptr(p.Packet.KernargAddress)
	segment := f.r.readBytes(f.ctx, ptr, 48)
	if int(f.page(ptr).DeviceID) != i || !bytes.Equal(p.Preload.Data[:8], segment[:8]) ||
		!bytes.Equal(segment[:16], []byte{123, 0, 0, 0, 8, 0, 0, 0, 200, 1, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("wrong placement or arguments %x", segment)
	}
	var trailer waveTrailer
	_, err := binary.Decode(segment[16:], binary.LittleEndian, &trailer)
	if err != nil || trailer != (waveTrailer{uint64(c.ClockOutput.Address), 4, 4, 2, 8, 128, 0}) {
		t.Fatalf("wrong trailer %+v: %v", trailer, err)
	}
}

func TestWaveClockRecycledLog(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.Allocator = AllocatorBuddy })
	const size = 4096 + 16
	r := f.r
	stale := r.AllocateMemory(f.ctx, size)
	r.writeBytes(f.ctx, stale, bytes.Repeat([]byte{0x4f}, size))
	frame := f.frame(stale)
	r.MarkBuffersDirty(f.ctx)
	f.free(stale)
	out := r.allocateWaveLog(f.q, size, gpuWaveLog)
	if !out.GPU || f.frame(out.Address) != frame {
		t.Fatal("fixture failed to recycle a GPU page")
	}
	roundTripClock(t, r)
	upload, ok := r.TakeCommand(f.q)
	if !ok || upload.Kind != CopyH2D || !upload.Internal || upload.Dst != out.Address ||
		upload.ByteSize != size || !r.NeedsFlush(f.ctx, upload.Dst, size) {
		t.Fatal("recycled log missing coherent initialization")
	}
	zero := r.readBytes(f.ctx, upload.Src, size)
	if !bytes.Equal(zero, make([]byte, size)) {
		t.Fatal("nonzero staging buffer")
	}
	r.writeBytes(f.ctx, upload.Dst, zero)
	r.CompleteCommand(f.q, upload, 0)
	r.state.Clock.Durations = []uint64{0}
	cmd := Command{ClockOrdinal: 1, ClockOutput: out}
	mustPanic(t, "missing or invalid wave", func() { r.completeWaveClock(cmd) })
}

func TestWaveClockLogPlacement(t *testing.T) {
	dir := t.TempDir()
	path := writeClockArchive(t, dir, clockELF(t, 0x4c, 64, 16), clockSource(), nil, "gfx942", gpuWaveLog)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows struct {
		Launches []json.RawMessage `json:"launches"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	replay := waveReplay{Arch: "gfx942", Images: make(map[string]waveImage)}
	if err := replay.addLaunch(rows.Launches[0], dir); err != nil {
		t.Fatal(err)
	}
	// Cached images must be checked against every subsequent launch.
	for _, value := range []string{"", `null`, `""`, `"cpu-fine-grained-kernarg"`, `"gpu-fine"`} {
		var replacement string
		if value != "" {
			replacement = `"wave_log_storage":` + value + ","
		}
		bad := bytes.Replace(rows.Launches[1], []byte(`"wave_log_storage":"gpu-coarse",`), []byte(replacement), 1)
		if err := replay.addLaunch(bad, dir); err == nil {
			t.Fatalf("accepted GPU object with wave_log_storage %q", value)
		}
	}
	legacy := t.TempDir()
	makeClockArchive(t, legacy)
	if err := newRuntimeFixture(t).r.EnableWaveClock(filepath.Join(legacy, "run.json"), "gfx942"); err != nil {
		t.Fatal(err)
	}
	other := waveReplay{Arch: "gfx942", Images: make(map[string]waveImage)}
	if err := other.addLaunch(rows.Launches[0], legacy); err == nil {
		t.Fatal("accepted legacy CPU image for a GPU launch")
	}
}

func TestWaveClockRejectsBadRecords(t *testing.T) {
	f := newRuntimeFixture(t)
	out := f.r.AllocateHostBuffer(f.q, 32)
	cmd := Command{ClockOrdinal: 1, ClockOutput: WaveClockBuffer{
		Context: out.Context, Address: out.Address, ByteSize: out.ByteSize,
	}}
	f.r.state.Clock.Durations = []uint64{0}
	for _, pairs := range [][2][2]uint64{
		{{0, 0}, {12, 15}}, {{11, 12}, {13, 12}}, {{56, 56}, {56, 56}}, {{1, 2}, {3, math.MaxUint64}},
	} {
		if err := f.r.WriteHost(out, pairs); err != nil {
			t.Fatal(err)
		}
		mustPanic(t, "wave clock launch 1", func() { f.r.completeWaveClock(cmd) })
		if f.r.state.Clock.Durations[0] != 0 {
			t.Fatal("accepted invalid pair")
		}
	}
}

func TestWaveClockRejectsMismatches(t *testing.T) {
	f := newRuntimeFixture(t)
	path, original := makeClockArchive(t, t.TempDir())
	if err := f.r.EnableWaveClock(path, "gfx950"); err == nil {
		t.Fatal("accepted wrong target")
	}
	if err := f.r.EnableWaveClock(path, "gfx942"); err != nil {
		t.Fatal(err)
	}
	bind := f.r.bindWaveClock
	grid, group := [3]uint32{32, 16, 1}, [3]uint16{8, 16, 1}
	mustPanic(t, "expected probe", func() { bind(1, original, [3]uint32{16, 32, 1}, group, false) })
	bad := *original
	bad.SourceSHA256 = [32]byte{}
	mustPanic(t, "embedded ELF", func() { bind(1, &bad, grid, group, false) })
	bad = *original
	bad.Symbol = &elf.Symbol{Name: "other"}
	mustPanic(t, "got other", func() { bind(1, &bad, grid, group, false) })
	bind(1, original, grid, group, false)
	bind(1, original, grid, group, false)
	mustPanic(t, "unexpected launch 3", func() { bind(1, original, grid, group, false) })
	for _, ext := range []string{".hsaco", ".idx", ".json"} {
		dir := t.TempDir()
		path, _ := makeClockArchive(t, dir)
		name, err := filepath.Glob(filepath.Join(dir, strings.Repeat("?", 64)+"*"+ext))
		if err != nil || len(name) != 1 {
			t.Fatalf("find %s: %v", ext, err)
		}
		if err := os.WriteFile(name[0], []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := newRuntimeFixture(t).r.EnableWaveClock(path, "gfx942"); err == nil {
			t.Fatalf("accepted bad %s", ext)
		}
	}
}

func TestWaveClockLayout(t *testing.T) {
	l := waveLaunch{Grid: []uint32{66, 4, 6}, Group: []uint16{33, 2, 3}}
	if got, n, err := l.layout(); err != nil || n != 512 || got != (waveTrailer{0, 2, 4, 4, 33, 66, 0}) {
		t.Fatalf("wrong partial wave count: %+v, %d, %v", got, n, err)
	}
	for _, grid := range [][]uint32{{32, 1}, {0, 4, 6}, {65, 4, 6}, {33, 2, math.MaxUint32}, {66, 4, 6, 1}} {
		l.Grid = grid
		if _, _, err := l.layout(); err == nil {
			t.Fatalf("accepted bad grid %v", grid)
		}
	}
}

func TestWaveClockImageChecks(t *testing.T) {
	raw := clockELF(t, 0x4f, 64, 16)
	co, err := insts.LoadCDNAReplayImage(raw, "gfx950", "probe")
	if err != nil || co.KernargPreloadLength != 2 || co.KernargSegmentByteSize != 48 {
		t.Fatalf("gfx950 preload: %v, error %v", co, err)
	}
	if _, err := insts.LoadCDNAReplayImage(raw, "gfx942", "probe"); err == nil {
		t.Fatal("accepted other GPU")
	}
	if _, err := insts.LoadCDNAReplayImage(raw, "gfx950", "other"); err == nil {
		t.Fatal("accepted other kernel")
	}
	// The probe is the first non-null ELF64 symbol at .dynsym + 24.
	oversized := bytes.Clone(raw)
	binary.LittleEndian.PutUint64(oversized[512+24+16:], 272) // .text is only 268 bytes.
	if _, err := insts.LoadCDNAReplayImage(oversized, "gfx950", "probe"); err == nil {
		t.Fatal("accepted an entry extending beyond .text")
	}
	// Break the entry offset, size, register layout and preload independently.
	for _, off := range []int{16, 8, 52, 58} {
		invalid := bytes.Clone(raw)
		invalid[584+off] ^= 1
		if _, err := insts.LoadCDNAReplayImage(invalid, "gfx950", "probe"); err == nil {
			t.Fatalf("accepted corrupt descriptor at offset %d", off)
		}
	}
}

func TestWaveClockManifestChecks(t *testing.T) {
	dir := t.TempDir()
	path, _ := makeClockArchive(t, dir)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{`"private_segment_size":0`, `"private_segment_size":null`},
		{`"private_segment_size":0`, `"private_segment_size":32`},
		{`"group_segment_size":40`, `"group_segment_size":4`},
		{`"kernel_symbol":"probe"`, `"kernel_symbol":"other"`},
		{`"cpu-fine-kernarg"`, `"unknown"`},
		{`"gpu-coarse"`, `"gpu-coarse","duration_ns":100`},
		{`"wave-clock-v1"`, `"unknown"`},
	} {
		s := strings.Replace(string(data), change[0], change[1], 1)
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := newRuntimeFixture(t).r.EnableWaveClock(path, "gfx942"); err == nil {
			t.Fatalf("accepted manifest mutation %v", change)
		}
	}
}

func TestWaveClockSourceABI(t *testing.T) {
	f := newRuntimeFixture(t)
	path, original := makeClockArchive(t, t.TempDir())
	if err := f.r.EnableWaveClock(path, "gfx942"); err != nil {
		t.Fatal(err)
	}
	grid, group := [3]uint32{32, 16, 1}, [3]uint16{8, 16, 1}
	bind := func() { f.r.bindWaveClock(1, original, grid, group, false) }
	original.SourceSHA256[0] ^= 1
	mustPanic(t, "differs from archive source", bind)
	original.SourceSHA256[0] ^= 1
	original.KernelCodeEntryByteOffset = 256
	mustPanic(t, "unsupported source image with linked data", bind)
	original.KernelCodeEntryByteOffset = 0
	original.LinkedReadOnlyData = true
	for _, shared := range []bool{false, true} {
		mustPanic(t, "unsupported source image with linked data", func() {
			f.r.bindWaveClock(1, original, grid, group, shared)
		})
	}
	original.LinkedReadOnlyData = false
	original.KernargSegmentByteSize++
	mustPanic(t, "source ABI or resource mismatch", bind)
	original.KernargSegmentByteSize--
	mustPanic(t, "arguments do not fit 12 bytes", func() {
		f.r.EnqueueLaunchKernel(f.q, original, grid, group, &[4]uint32{})
	})
}

func TestWaveClockRejectsIncompatibleMetadata(t *testing.T) {
	for _, tc := range []struct {
		waveSize, align int
		want            string
	}{
		{32, 16, "inconsistent HSA metadata"},
		{64, 32, "ELF and archive kernarg layouts differ"},
	} {
		raw := clockELF(t, 0x4c, tc.waveSize, tc.align)
		path, _ := makeClockImageArchive(t, t.TempDir(), raw)
		err := newRuntimeFixture(t).r.EnableWaveClock(path, "gfx942")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("wave size %d, alignment %d: got %v, want %q", tc.waveSize, tc.align, err, tc.want)
		}
	}
}

func TestWaveClockRejectsUnindexedConstants(t *testing.T) {
	dir := t.TempDir()
	raw := clockELF(t, 0x4c, 64, 16)
	path, _ := makeClockImageArchive(t, dir, raw)
	name := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256(raw)))
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"constant_ranges":null`), []byte(`"constant_ranges":[[1100,8]]`), 1)
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = newRuntimeFixture(t).r.EnableWaveClock(path, "gfx942")
	if err == nil || !strings.Contains(err.Error(), "archive index") {
		t.Fatalf("accepted unindexed constants or failed for a different reason: %v", err)
	}
}

func TestWaveClockDynamicLDS(t *testing.T) {
	f := newRuntimeFixture(t)
	path, original := makeClockArchive(t, t.TempDir())
	if err := f.r.EnableWaveClock(path, "gfx942"); err != nil {
		t.Fatal(err)
	}
	grid, group := [3]uint32{32, 16, 1}, [3]uint16{8, 16, 1}
	args := struct{ Local LocalPtr }{}
	launch := func() { f.r.EnqueueLaunchKernel(f.q, original, grid, group, &args) }
	original.GroupSegmentByteSize = 7
	mustPanic(t, "source ABI or resource mismatch", launch)
	// The static image needs 8 bytes. The application reserves 32 more
	// directly in the launch metadata, matching the 40-byte packet.
	original.GroupSegmentByteSize = 40
	launch()
	cmd := f.r.queue(f.q).Pending
	got := cmd[len(cmd)-1]
	if got.Packets[0].Packet.GroupSegmentSize != 40 || got.Code.Meta.GroupSegmentByteSize != 40 {
		t.Fatal("lost dynamic LDS reserved in launch metadata")
	}
	clock := f.r.state.Clock
	if clock.Images[clock.Launches[0].Object].Code.Meta.GroupSegmentByteSize != 8 {
		t.Fatal("modified shared archive descriptor")
	}
	args.Local = 4
	mustPanic(t, "group segment 44, expected 40", launch)
}

func TestWaveClockImageTarget(t *testing.T) {
	for _, processor := range []string{"gfx942", "gfx950", "gfx90a"} {
		target := "amdgcn-amd-amdhsa--" + processor + ":sramecc+:xnack-"
		raw := clockELF(t, 0x4c, 64, 16, target)
		_, err := insts.LoadCDNAReplayImage(raw, "gfx942", "probe")
		if (err == nil) != (processor == "gfx942") {
			t.Errorf("gfx942 ELF, target %s: %v", target, err)
		}
	}
}

func TestWaveClockSampleCoordinates(t *testing.T) {
	l := waveLaunch{Grid: []uint32{24, 64, 2}, Group: []uint16{8, 16, 1}}
	layout, _, err := l.layout()
	if err != nil {
		t.Fatal(err)
	}
	got := layout.sample(19, 2*(1+3*(2+4*1))+1, 55, 71)
	want := WaveClockSample{Ordinal: 19, X: 1, Y: 2, Z: 1, Wave: 1, BeginTick: 55, EndTick: 71}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
