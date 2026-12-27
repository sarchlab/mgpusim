package calibration

import (
	"fmt"

	"github.com/sarchlab/akita/v5/sim/datarecording"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const waveTable = "mgpusim$kernel_wave_spans"

type waveRow struct {
	LaunchID                             int `akita_data:"unique"`
	ABI, Arch, Kernel                    string
	SourceSHA256, ObjectSHA256           string
	KernargStorage, WaveLogStorage       string
	GridX, GridY, GridZ                  uint32
	GroupX, GroupY, GroupZ               uint16
	PrivateSegmentSize, GroupSegmentSize uint32
	BeginTick, EndTick, DurationNS       uint64
}

// Deferred cleanup can run even on a verification failure. Validate the
// complete run before creating the table so a partial run has no results.
func (r *waveReplay) record(rt *runtime.Runtime, rec datarecording.DataRecorder) error {
	if r.Next == 0 || r.Next != len(r.Launches) || rt.LaunchCount() != r.Next {
		return fmt.Errorf("wave clock: submitted %d launches, expected %d", rt.LaunchCount(), len(r.Launches))
	}
	for i, span := range r.Spans {
		if span.EndTick <= span.BeginTick {
			return fmt.Errorf("wave clock: incomplete launch %d", i+1)
		}
	}
	if !rt.SimulationEnded() {
		return fmt.Errorf("wave clock: host workload has not completed")
	}
	rec.CreateTable(waveTable, waveRow{})
	for i, l := range r.Launches {
		span := r.Spans[i]
		rec.InsertData(waveTable, waveRow{
			LaunchID: i + 1, ABI: waveABI, Arch: r.Arch, Kernel: l.Kernel,
			SourceSHA256: l.Source, ObjectSHA256: l.Object,
			KernargStorage: l.Storage, WaveLogStorage: l.LogStorage,
			GridX: l.Grid[0], GridY: l.Grid[1], GridZ: l.Grid[2],
			GroupX: l.Group[0], GroupY: l.Group[1], GroupZ: l.Group[2],
			PrivateSegmentSize: l.Private, GroupSegmentSize: l.Local,
			BeginTick: span.BeginTick, EndTick: span.EndTick, DurationNS: (span.EndTick - span.BeginTick) * 10,
		})
	}
	return nil
}

const waveSampleTable = "mgpusim$wave_clock"

type waveSample struct {
	LaunchID, X, Y, Z, Wave int
	BeginTick, EndTick      uint64
}

func (t waveTrailer) sample(id int, index, begin, end uint64) waveSample {
	group := int(index) / int(t.WavesPerGroup)
	return waveSample{
		LaunchID: id, X: group % int(t.GroupsX), Y: group % int(t.GroupsXY) / int(t.GroupsX),
		Z: group / int(t.GroupsXY), Wave: int(index) % int(t.WavesPerGroup),
		BeginTick: begin, EndTick: end,
	}
}
