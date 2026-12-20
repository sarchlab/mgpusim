package cu

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestPreloadAndSystemRegistersSurviveCheckpoint(t *testing.T) {
	for _, words := range []uint8{0, 1, 2} {
		spec := DefaultSpec()
		spec.IsCDNA3 = true
		c := checkpointCU(t, spec)
		g := checkpointGroup(c)
		g.raw().IDX = 21
		g.raw().Packet.Packet.KernelObject = 4096
		g.raw().Packet.Packet.KernargAddress = 8192
		g.raw().CodeObject.Version = insts.CodeObjectV5
		g.raw().CodeObject.Meta = insts.KernelCodeObjectMeta{
			EnableSgprKernargSegmentPtr: true, MachineVersionMajor: 9, ComputePgmRsrc2: 4<<1 | 1<<7, KernargPreloadLength: 2,
		}
		p := kernels.KernargPreload{Dwords: words}
		p.Data[0], p.Data[4] = 33, 77
		g.state().Request.Payload = protocol.MapWGReq{Preload: p}
		w := g.waves()[0]
		c = roundTripCUState(t, c)
		w = c.wave(w.handle)
		c.WfDispatcher.DispatchWf(w, protocol.WfDispatchLocation{})
		pc := uint64(4096)
		want := []uint32{8192, 0, 0, 0, 21}
		if words == 2 {
			pc += 256
			want[2], want[3] = 33, 77
		}
		if w.PC() != pc {
			t.Fatalf("%d words: pc %#x, want %#x", words, w.PC(), pc)
		}
		for i, v := range want {
			data := make([]byte, 4)
			c.SRegFile.Read(RegisterAccess{Reg: insts.SReg(i), RegCount: 1, Data: data})
			if string(data) != string(insts.Uint32ToBytes(v)) {
				t.Fatalf("%d words: s%d=%x, want %d", words, i, data, v)
			}
		}
	}
}

var _ = Describe("WfDispatcher", func() {
	var (
		cu           *ComputeUnit
		wfDispatcher *WfDispatcherImpl
	)

	BeforeEach(func() {
		cu = newTestComputeUnit("CU", nil)

		sRegFile := NewSimpleRegisterFile(uint64(3200*4), 0)
		cu.SRegFile = sRegFile

		for i := 0; i < 4; i++ {
			vRegFile := NewSimpleRegisterFile(uint64(16384*4), 1024)
			cu.VRegFile = append(cu.VRegFile, vRegFile)
		}

		wfDispatcher = NewWfDispatcher(cu)
	})

	It("places workgroup IDs after reserved kernarg SGPRs", func() {
		group := kernels.NewWorkGroup(testIDs.NewID())
		group.IDX = 11
		group.SizeX, group.SizeY, group.SizeZ = 64, 1, 1
		wf := newTestRawWave(nil)
		setTestGroup(wf, newTestRawGroup(group, messaging.Msg{Payload: protocol.MapWGReq{}}))
		co := &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			EnableSgprKernargSegmentPtr: true, MachineVersionMajor: 9, ComputePgmRsrc2: 13<<1 | 1<<7,
		}}
		setTestCodeObject(wf.group(), co)
		setTestPacket(wf.group(), new(kernels.HsaKernelDispatchPacket))
		wfDispatcher.DispatchWf(wf, protocol.WfDispatchLocation{})
		data := make([]byte, 4)
		cu.SRegFile.Read(RegisterAccess{Reg: insts.SReg(13), RegCount: 1, Data: data})
		Expect(data).To(Equal(insts.Uint32ToBytes(11)))
		cu.SRegFile.Read(RegisterAccess{Reg: insts.SReg(2), RegCount: 1, Data: data})
		Expect(data).To(Equal(insts.Uint32ToBytes(0)))
	})
	It("should dispatch wavefront", func() {
		rawWf := kernels.NewWavefront(testIDs.NewID())
		rawWG := kernels.NewWorkGroup(testIDs.NewID())
		rawWf.WG = rawWG
		rawWG.SizeX = 256
		rawWG.SizeY = 1
		rawWG.SizeZ = 1
		wfDispatchInfo := protocol.WfDispatchLocation{
			WavefrontID: rawWf.UID,
			SIMDID:      1,
			VGPROffset:  16,
			SGPROffset:  8,
			LDSOffset:   512,
		}

		co := &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}}
		co.KernelCodeEntryByteOffset = 256
		packet := new(kernels.HsaKernelDispatchPacket)
		packet.KernelObject = 65536

		wf := newTestRawWave(rawWf)
		wg := newTestRawGroup(rawWG, messaging.Msg{Payload: protocol.MapWGReq{}})
		setTestGroup(wf, wg)
		setTestCodeObject(wf.group(), co)
		setTestPacket(wf.group(), packet)
		//req := mgpusim.NewDispatchWfReq(nil, cu.ToACE, 10, nil)
		wfDispatcher.DispatchWf(wf, wfDispatchInfo)

		//Expect(len(engine.ScheduledEvent)).To(Equal(1))
		Expect(wf.execution().SIMDID).To(Equal(1))
		Expect(wf.execution().VRegOffset).To(Equal(16))
		Expect(wf.execution().SRegOffset).To(Equal(8))
		Expect(wf.execution().LDSOffset).To(Equal(512))
		Expect(wf.PC()).To(Equal(uint64(65536 + 256)))
	})
})
