package cu

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type startRecorder struct {
	tasks.NopObserver
	started []tasks.Task
}

func (r *startRecorder) TaskStarted(t tasks.Task) { r.started = append(r.started, t) }

func TestTheUnitsOfABuiltComputeUnitNameTheirTasks(t *testing.T) {
	c := checkpointCUWithTracking(t, true)
	wave := checkpointGroup(c).waves()[0]
	inst := checkpointInstruction(t, c)
	wave.setTestInst(inst)
	recorder := &startRecorder{}
	c.comp.TaskTracker().Subscribe(recorder)

	for _, decoder := range []SubComponent{c.ScalarDecoder, c.VectorDecoder, c.LDSDecoder, c.VectorMemDecoder} {
		decoder.(*DecodeUnit).startDecodeSubtask(inst.ID)
	}
	c.SIMDUnit[1].(*SIMDUnit).logPipelineTaskStart(inst.ID)
	c.beginInstruction(wave, inst.ID)

	var got []string
	for _, task := range recorder.started {
		got = append(got, task.Kind+" "+task.What+" at "+task.Location)
	}
	want := []string{
		"pipeline CU.decode_scalar at CU.decode_scalar",
		"pipeline CU.decode_vector at CU.decode_vector",
		"pipeline CU.decode_lds at CU.decode_lds",
		"pipeline CU.decode_vmem at CU.decode_vmem",
		"pipeline CU.SIMD1.Special at CU.SIMD1.Special",
		"inst Special at CU.Special",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("started tasks:\n%q, want\n%q", got, want)
	}
	if unit := c.names.units[insts.ExeUnitVMem]; unit != "CU.VMem" {
		t.Fatalf("name of the vector memory unit: %q", unit)
	}
}
