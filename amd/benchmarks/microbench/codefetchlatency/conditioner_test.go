package codefetchlatency

import (
	"debug/elf"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestConditionerPreservesLinkage(t *testing.T) {
	const section = 0x1e00
	entry := func(value uint64) *insts.KernelCodeObject {
		return &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{},
			Symbol: &elf.Symbol{Value: value, Size: 8}}
	}
	data := make([]byte, 1032)
	copy(data[4:], []byte{0, 0, 0x81, 0xbf})
	data[1024] = 0x75
	warm, target := entry(section), entry(section+1024)
	digest := [32]byte{42}
	warm.SourceSHA256, target.SourceSHA256 = digest, digest
	if err := linkEntries(section, data, warm, target); err != nil {
		t.Fatal(err)
	}
	if warm.SourceSHA256 != [32]byte{} || target.SourceSHA256 != digest {
		t.Fatal("only the redirected conditioner must lose its source identity")
	}
	if warm.Symbol.Size != 4 || warm.Symbol.Value != section+4 ||
		warm.KernelCodeEntryByteOffset != 0xe04 || target.KernelCodeEntryByteOffset != 0x1200 ||
		&warm.Data[0] != &target.Data[0] || target.Data[0x1200] != 0x75 {
		t.Fatal("expected one shared image with original offsets across page boundary")
	}
	warm = entry(section)
	data[6] = 0
	if err := linkEntries(section, data, warm, target); err == nil {
		t.Fatal("accepted non-terminating warmer")
	}
	target.Symbol.Size += 4
	warm = entry(section)
	data[6] = 0x81
	if err := linkEntries(section, data, warm, target); err == nil {
		t.Fatal("accepted truncated target")
	}
}

func TestConditionerRejectsMissingOrIncompatibleWarmer(t *testing.T) {
	for _, image := range [][]byte{[]byte("not ELF"), cdna3HSACOBytes, cdna4HSACOBytes} {
		b := &Benchmark{State: &State{Arch: arch.CDNA3, WarmerImage: image}}
		if err := b.loadProgram(); err == nil {
			t.Fatal("accepted incompatible image")
		}
	}
}
