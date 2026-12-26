package runtime

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Add a local, static-only object to the existing synthetic ELF. A target
// launch enters the probe 256 bytes before the original kernel body.
func linkedClockELF(t *testing.T, mach uint32, source bool) []byte {
	t.Helper()
	raw := clockELF(t, mach, 64, 16)
	le := binary.LittleEndian
	header := func(i int) []byte { return raw[64+i*64 : 64+(i+1)*64] }
	le.PutUint16(raw[60:], 7)
	names := raw[448 : 448+le.Uint64(header(1)[32:])]
	le.PutUint64(header(1)[24:], uint64(len(raw)))
	le.PutUint64(header(1)[32:], uint64(len(names)+len(".symtab\x00table\x00")))
	raw = append(raw, names...)
	raw = append(raw, ".symtab\x00table\x00"...)

	// Move .rodata to the end of the file to make space for the table.
	le.PutUint64(header(3)[8:], uint64(elf.SHF_ALLOC))
	le.PutUint64(header(3)[24:], uint64(len(raw)))
	le.PutUint64(header(3)[32:], 72)
	if source {
		le.PutUint64(raw[512+24+8:], 1536)
		le.PutUint64(raw[512+24+16:], 12)
		le.PutUint32(raw[584+8:], 12)
		le.PutUint64(raw[584+16:], 512)
	}
	raw = append(raw, raw[584:648]...)
	raw = append(raw, "abcdefgh"...)
	// The new section header fits where the section names used to be.
	h := elf.Section64{Name: uint32(len(names)), Type: uint32(elf.SHT_SYMTAB),
		Off: uint64(len(raw)), Size: 96, Link: 1, Entsize: 24}
	if _, err := binary.Encode(header(6), le, h); err != nil {
		t.Fatal(err)
	}
	raw = append(raw, raw[512:584]...)
	sym := elf.Sym64{Name: uint32(len(names) + 8), Info: byte(elf.STT_OBJECT), Shndx: 3, Value: 1088, Size: 8}
	raw, err := binary.Append(raw, le, sym)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestWaveClockLinkedReadOnly(t *testing.T) {
	source := linkedClockELF(t, 0x4c, true)
	target := linkedClockELF(t, 0x4c, false)
	load := func(prefix string) *insts.KernelCodeObject {
		return insts.LoadCDNAKernelWithReadOnlyData(source, "probe",
			insts.ReadOnlyConstant{Name: "table", Data: []byte(prefix)})
	}
	first := load("XYZ")
	path := writeClockArchive(t, t.TempDir(), target, first, [][]uint64{{1088, 8}}, "gfx942", gpuWaveLog)
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.CodeAtImageOffset = true })
	r := f.r
	if err := r.EnableWaveClock(path, "gfx942"); err != nil {
		t.Fatal(err)
	}
	grid, group := [3]uint32{32, 16, 1}, [3]uint16{8, 16, 1}
	launch := func(co *insts.KernelCodeObject) Command {
		args := struct{ Local LocalPtr }{32}
		r.EnqueueLaunchKernel(f.q, co, grid, group, &args)
		q := r.queue(f.q)
		return q.Pending[len(q.Pending)-1]
	}
	launch(first)
	pending := len(r.queue(f.q).Pending)
	roundTripClock(t, r)
	restored := r.queue(f.q).Pending
	if len(restored) != pending || pending == 0 || restored[pending-1].ClockOrdinal != 1 {
		t.Fatal("checkpoint did not preserve the first queued launch")
	}
	firstCmd := restored[pending-1]
	secondCmd := launch(load("!"))
	for i, cmd := range []Command{firstCmd, secondCmd} {
		start := cmd.Code.Meta.KernelCodeEntryByteOffset
		pc := cmd.Packets[0].Packet.KernelObject + start
		want := []string{"XYZdefgh", "!bcdefgh"}[i]
		if start != 256 || pc%r.pageSize() != 1280 || !bytes.Equal(cmd.Code.Data[start:], target[648:916]) ||
			string(cmd.Code.Data[64:72]) != want || binary.LittleEndian.Uint32(cmd.Code.Data[8:]) != 48 {
			t.Fatalf("incorrect linked upload %d at PC %#x", i, pc)
		}
	}
	image := r.state.Clock.Images[r.state.Clock.Launches[0].Object]
	if string(image.Code.Data[64:72]) != "abcdefgh" || len(r.state.Codes) != 2 {
		t.Fatal("updates aliased a cached image")
	}
}

func TestWaveClockReadOnlyLookup(t *testing.T) {
	for arch, mach := range map[string]uint32{"gfx942": 0x4c, "gfx950": 0x4f} {
		raw := linkedClockELF(t, mach, false)
		co, data, err := insts.LoadCDNAReplayArchive(raw, arch, "probe", [][]uint64{{1088, 8}})
		if err != nil {
			t.Fatal(err)
		}
		source := linkedClockELF(t, mach, true)
		original := insts.LoadCDNAKernelWithReadOnlyData(source, "probe")
		if err := data.Initialize(co, original); err != nil || data.Descriptor != 1024 ||
			string(co.Data[64:72]) != "abcdefgh" {
			t.Fatalf("lost static table on %s: %v", arch, err)
		}
		plain := insts.LoadKernelCodeObjectFromBytes(source, "probe")
		if err := data.Initialize(co, plain); err != nil {
			t.Fatalf("auxiliary entry on %s: %v", arch, err)
		}
		plain.Symbol.Value += 256
		requireReadOnlyError(t, data.Initialize(co, plain), "unsupported source image with linked data")
	}
}

func requireReadOnlyError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error containing %q, got %v", want, err)
	}
}

func TestWaveClockReadOnlyPrefixIdentity(t *testing.T) {
	for arch, mach := range map[string]uint32{"gfx942": 0x4c, "gfx950": 0x4f} {
		t.Run(arch, func(t *testing.T) {
			checkReadOnlyPrefix(t, arch, mach)
		})
	}
}

func checkReadOnlyPrefix(t *testing.T, arch string, mach uint32) {
	t.Helper()
	source := linkedClockELF(t, mach, true)
	raw := linkedClockELF(t, mach, false)
	load := func(image []byte) (*insts.KernelCodeObject, insts.ReplayReadOnly) {
		t.Helper()
		co, data, err := insts.LoadCDNAReplayArchive(image, arch, "probe", [][]uint64{{1088, 8}})
		if err != nil {
			t.Fatal(err)
		}
		return co, data
	}
	co, data := load(raw)
	before := bytes.Clone(co.Data)
	empty := insts.LoadCDNAKernelWithReadOnlyData(source, "probe", insts.ReadOnlyConstant{Name: "table"})
	if err := data.Initialize(co, empty); err != nil || !bytes.Equal(co.Data, before) {
		t.Fatalf("empty prefix must leave the entire image unchanged: %v", err)
	}
	co.Data = co.Data[:71] // The final byte of the eight-byte object is missing.
	requireReadOnlyError(t, data.Initialize(co, empty), "truncated read-only object")

	// The address and size match, but the archive only defines Table.
	renamed := bytes.Replace(raw, []byte("\x00table\x00"), []byte("\x00Table\x00"), 1)
	co, data = load(renamed)
	write := insts.LoadCDNAKernelWithReadOnlyData(source, "probe",
		insts.ReadOnlyConstant{Name: "table", Data: []byte{1}})
	for _, original := range []*insts.KernelCodeObject{empty, write} {
		requireReadOnlyError(t, data.Initialize(co, original), `invalid read-only initialization for "table"`)
		if !bytes.Equal(co.Data, before) {
			t.Fatal("a mismatched symbol changed the archived image")
		}
	}
}

func TestWaveClockInvalidReadOnlyRanges(t *testing.T) {
	raw := linkedClockELF(t, 0x4c, false)
	for _, tc := range []struct {
		ranges [][]uint64
		want   string
	}{
		{nil, "constant ranges differ from ELF objects"},
		{[][]uint64{{1088}}, "invalid or overlapping read-only constant range"},
		{[][]uint64{{1088, 9}}, "invalid or overlapping read-only constant range"},
		{[][]uint64{{1088, 7}}, "invalid or overlapping read-only constant range"},
		{[][]uint64{{1088, 8}, {1088, 8}}, "constant ranges differ from ELF objects"},
	} {
		_, _, err := insts.LoadCDNAReplayArchive(raw, "gfx942", "probe", tc.ranges)
		requireReadOnlyError(t, err, tc.want)
	}
	for _, tc := range []struct {
		change func([]byte)
		want   string
	}{
		{func(b []byte) { b[64+3*64+8] |= byte(elf.SHF_WRITE) }, "unsupported writable object"},
		{func(b []byte) { b[64+4*64+4] = byte(elf.SHT_REL) }, "requires a fully linked image"},
		{func(b []byte) { binary.LittleEndian.PutUint64(b[len(b)-16:], 1084) }, "overlaps a kernel descriptor"},
	} {
		b := bytes.Clone(raw)
		tc.change(b)
		start := binary.LittleEndian.Uint64(b[len(b)-16:])
		_, _, err := insts.LoadCDNAReplayArchive(b, "gfx942", "probe", [][]uint64{{start, 8}})
		requireReadOnlyError(t, err, tc.want)
	}
}
