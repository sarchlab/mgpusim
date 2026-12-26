// Package sample composes the hardware and reporting used by command-line examples.
package sample

import (
	"errors"
	"log"
	_ "net/http/pprof"
	"os"
	"slices"
	"sync"

	"github.com/rs/xid"
	"github.com/sarchlab/akita/v5/monitoring"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem/emugpu"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig"
)

// Config holds platform and workload options for a sample.
type Config struct {
	Timing, Verify, Parallel, UseUnifiedMemory bool
	ArchType                                   arch.Type
	GPUType                                    string
	MI300XMemoryBytes                          uint64
	MI300XL2DirIssueWindow                     int
	MI300XProfilerPass                         bool
	MI300XXCDSkew                              bool
	MI300XCUStart                              [8][4]int
	GPUIDs                                     []int
	// WaferMeshWidth and WaferMeshHeight set the mesh of a waferscale GPU.
	// Zero keeps the default mesh.
	WaferMeshWidth, WaferMeshHeight int
}

func ParseConfig() Config { var c Config; c.parseFlag(); return c }

type assembly struct {
	Config
	simulation *simulation.Simulation
	gpuDriver  *gpuruntime.Runtime
	reporter   *reporter
	monitor    *monitoring.Monitor
}

// Build registers the chosen platform. The returned finish function flushes
// reports, completes ISA logs, and terminates the simulation after execution
// stops. Arrange to call finish with defer so error returns also release outputs.
// Repeated calls return the original result.
func (c *Config) Build() (*simulation.Simulation, *gpuruntime.Runtime, func() error) {
	log.SetFlags(log.Llongfile | log.Ldate | log.Ltime)
	a := assembly{Config: *c}
	a.initSimulation()
	if c.Timing {
		c.warnDeprecatedTarget()
		a.buildTimingPlatform()
	} else {
		a.buildEmuPlatform()
	}
	if *waferConfigHTMLFlag != "" {
		writeWaferConfigPageAndExit(*c, a.simulation)
	}
	a.createUnifiedGPUs()
	c.GPUIDs = a.GPUIDs
	s, r, report := a.simulation, a.gpuDriver, a.reporter
	if *waveClock != "" {
		if err := c.enableWaveClock(r, *waveClock); err != nil {
			panic(err)
		}
	}
	if *reportWaveClock {
		if *waveClock == "" {
			panic("-report-wave-clock requires -wave-clock")
		}
		const table = "mgpusim_wave_clock"
		recorder := s.DataRecorder()
		recorder.CreateTable(table, gpuruntime.WaveClockSample{})
		r.SetWaveClockObserver(func(sample gpuruntime.WaveClockSample) {
			recorder.InsertData(table, sample)
		})
	}
	return s, r, sync.OnceValue(func() error {
		if err := finishSimulation(s, report); err != nil {
			return err
		}
		if *waveClock == "" {
			return nil
		}
		return writeWaveClock(r)
	})
}

// Configure applies software workload choices without constructing hardware.
func (c Config) Configure(b benchmarks.Benchmark) {
	b.SelectGPU(c.GPUIDs)
	if c.UseUnifiedMemory {
		b.SetUnifiedMemory()
	}
	b.SetVerification(c.Verify)
}
func (r *assembly) initSimulation() {
	builder := simulation.MakeBuilder()
	// Timing reports always subscribe to kernel and per-GPU busy time, even
	// without report flags. Emulation needs tracking only for monitor/visual
	// tracing, which the simulation builder enables with those options.
	if r.Timing {
		builder = builder.WithTaskSelection(timingTaskSelection())
	}

	if r.Parallel {
		builder = builder.WithParallelEngine()
	}

	if !*disableAkitaRTM {
		mb := monitoring.MakeBuilder()
		if *customPortForAkitaRTM > 0 {
			mb = mb.WithPortNumber(*customPortForAkitaRTM)
		}
		r.monitor = mb.Build()
		builder = builder.WithMonitor(r.monitor)
	}

	if *visTracing {
		builder = builder.WithVisTracingOnStart()
		builder = withRecordedSource(builder)
	}

	// Only honor -metric-file-name when it is explicitly set, so the
	// default output name stays the v4-compatible "akita_sim_<id>".
	output := "akita_sim_" + xid.New().String()
	explicitOutput := metricFileNameFlagIsSet() && *filenameFlag != ""
	if explicitOutput {
		output = *filenameFlag
	}
	// beta.10 always appends this suffix to the supplied base name.
	output += ".sqlite3"
	// Preserve the sample CLI's replacement behavior for an explicit filename.
	// Akita rc1 itself only creates recordings at previously unused paths.
	if explicitOutput {
		if err := os.Remove(output); err != nil && !os.IsNotExist(err) {
			panic(err)
		}
	}
	builder = builder.WithOutputPath(output)

	r.simulation = builder.Build()
}

func (r *assembly) buildEmuPlatform() {
	b := emusystem.MakeBuilder().
		WithSimulation(r.simulation).
		WithNumGPUs(slices.Max(r.GPUIDs)).
		WithArchitecture(r.ArchType)
	if r.ArchType == arch.CDNA4 {
		b = b.WithLog2PageSize(21).WithMemoryBytes(288 << 30)
	}
	if r.ArchType.IsCDNA() {
		b = b.WithMemoryBytes(r.MI300XMemoryBytes)
	}

	if *isaDebug {
		b = b.WithDebugISA()
	}

	r.gpuDriver = b.Build()
}

func (r *assembly) buildTimingPlatform() {
	b := timingconfig.MakeBuilder().WithMonitor(r.monitor).
		WithSimulation(r.simulation).
		WithNumGPUs(slices.Max(r.GPUIDs)).
		WithGPUType(r.GPUType).
		WithMI300XMemoryBytes(r.MI300XMemoryBytes).
		WithMI300XL2DirIssueWindow(r.MI300XL2DirIssueWindow).
		WithMI300XProfilerPass(r.MI300XProfilerPass).
		WithMI300XPlacement(r.MI300XCUStart, r.MI300XXCDSkew)

	if r.WaferMeshWidth != 0 && r.WaferMeshHeight != 0 {
		b = b.WithWaferScaleMesh(r.WaferMeshWidth, r.WaferMeshHeight)
	}

	if *magicMemoryCopy {
		b = b.WithMagicMemoryCopy()
	}

	r.gpuDriver = b.Build()
	r.reporter = newReporter(r.simulation)
}

func (r *assembly) createUnifiedGPUs() {
	if *unifiedGPUFlag == "" {
		return
	}

	unifiedGPUID := r.gpuDriver.CreateUnifiedGPU(0, r.GPUIDs)
	r.GPUIDs = []int{unifiedGPUID}
}

func (c Config) ConfigureWithoutGPUs(b benchmarks.Benchmark) {
	if c.UseUnifiedMemory {
		b.SetUnifiedMemory()
	}
	b.SetVerification(c.Verify)
}

func finishSimulation(s *simulation.Simulation, report *reporter) error {
	if report != nil {
		report.report()
		report.dataRecorder.Flush()
	}
	return errors.Join(s.Terminate(), emugpu.CloseISADebuggers(s))
}
