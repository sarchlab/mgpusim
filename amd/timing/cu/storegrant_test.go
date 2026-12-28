package cu

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func newStoreDecoder() *DecodeUnit {
	c := newTestComputeUnit("CU", nil)
	c.comp.Spec.Texture.OldestStoreFirst = true
	d := NewDecodeUnit(c)
	c.VectorMemDecoder = d
	shared := &textureUnit{cu: c}
	for simd := range 2 {
		c.WfPools = append(c.WfPools, NewWavefrontPool(c, simd, 10))
		d.AddExecutionUnit(shared)
	}
	return d
}

func residentStore(d *DecodeUnit, simd int) *Wavefront {
	w := newTestWave()
	w.execution().SIMDID = simd
	testAddWave(d.cu.WfPools[simd], w)
	i := insts.NewInst()
	i.ExeUnit, i.FormatType, i.Segment, i.Opcode = insts.ExeUnitVMem, insts.FLAT, 2, 31
	w.setTestInst(testInst(testIDs.NewID(), i))
	return w
}

func checkStoreGrant(t *testing.T, d *DecodeUnit, expected waveHandle, remaining ...waveHandle) {
	t.Helper()
	d.Run()
	if got := d.cu.comp.State.Texture.Wave; got != expected {
		t.Fatalf("TA accepted wave %d, want %d", got, expected)
	}
	if q := d.state().ToDecode; !slices.Equal(q, remaining) {
		t.Fatalf("decoder kept %v, want %v", q, remaining)
	}
}

// Restore the queued stores and their pool membership in fresh storage.
//
//nolint:musttag // State uses Akita's default checkpoint field names.
func roundTripStoreGrantState(t *testing.T, c *ComputeUnit) {
	t.Helper()
	data, err := json.Marshal(c.comp.State)
	if err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	c.comp.State = restored
}

func TestStoreGrantKeepsOtherEntriesInOrder(t *testing.T) {
	d := newStoreDecoder()
	older := residentStore(d, 0)
	younger := residentStore(d, 0)
	other := residentStore(d, 1)
	d.AcceptWave(younger)
	d.AcceptWave(other)
	d.AcceptWave(older)
	// A full TA must leave the decoder intact, including on a stalled tick.
	d.cu.comp.State.Texture.Pending = []textureBatch{{}}
	checkStoreGrant(t, d, 0, younger.handle, other.handle, older.handle)
	roundTripStoreGrantState(t, d.cu)
	d.cu.comp.State.Texture.Pending = nil
	checkStoreGrant(t, d, older.handle, younger.handle, other.handle)
	d.cu.WfPools[0].RemoveWf(d.cu.wave(older.handle))
	d.cu.comp.State.Texture.Wave = 0
	checkStoreGrant(t, d, younger.handle, other.handle)
}

func TestStoreGrantDoesNotWaitForOlderWaveOrSkipSIMD(t *testing.T) {
	d := newStoreDecoder()
	_ = residentStore(d, 0)
	younger := residentStore(d, 0)
	other := residentStore(d, 1)
	d.AcceptWave(other)
	d.AcceptWave(younger)
	checkStoreGrant(t, d, other.handle, younger.handle)
	d.cu.comp.State.Texture.Wave = 0
	checkStoreGrant(t, d, younger.handle)
}

func TestStoreGrantRespectsOperationOrder(t *testing.T) {
	for _, tt := range []struct {
		name   string
		modify func(*insts.Inst)
	}{
		{"load", func(i *insts.Inst) { i.Opcode = 20 }},
		{"atomic", func(i *insts.Inst) { i.Opcode = 65 }},
		{"ordered", func(i *insts.Inst) { i.Opcode = 29; i.SC1 = true }},
		{"flat", func(i *insts.Inst) { i.Segment = 0 }},
		{"coherent", func(i *insts.Inst) { i.GlobalLevelCoherent = true }},
		{"buffer", func(i *insts.Inst) { i.FormatType = insts.MUBUF }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newStoreDecoder()
			older := residentStore(d, 0)
			younger := residentStore(d, 0)
			intervening := residentStore(d, 1)
			tt.modify(intervening.Inst())
			d.AcceptWave(younger)
			d.AcceptWave(intervening)
			d.AcceptWave(older)
			checkStoreGrant(t, d, younger.handle, intervening.handle, older.handle)
		})
	}
}

func TestStoreGrantPolicyDisabled(t *testing.T) {
	d := newStoreDecoder()
	d.cu.comp.Spec.Texture.OldestStoreFirst = false
	older := residentStore(d, 0)
	younger := residentStore(d, 0)
	d.AcceptWave(younger)
	d.AcceptWave(older)
	checkStoreGrant(t, d, younger.handle, older.handle)
}
