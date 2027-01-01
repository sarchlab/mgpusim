package sample

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/waferscale"
)

var timingFlag = flag.Bool("timing", false, "Run detailed timing simulation.")
var kernelOnlyTracing = flag.Bool("kernel-only-tracing", false,
	"With -timing, collect only kernel timing tasks. Detailed trace and metric flags restore full tracking.")
var maxInstCount = flag.Uint64("max-inst", 0,
	"Terminate the simulation after the given number of instructions is retired.")
var parallelFlag = flag.Bool("parallel", false,
	"Run the simulation in parallel.")
var isaDebug = flag.Bool("debug-isa", false, "Generate the ISA debugging file.")
var archFlag = flag.String("arch", "",
	`GPU architecture: cdna3 (gfx942), cdna4 (gfx950), or gcn3 (legacy). When
unset, it follows -gpu, and is cdna3 when -gpu is unset too.`)
var gpuTypeFlag = flag.String("gpu", "",
	`GPU model for timing simulation: mi300x, mi355x, waferscale, or
r9nano (deprecated). When unset, it follows -arch, and is mi300x when -arch is
unset too. waferscale is a mesh of R9 Nano-based tiles with the host in the
centre (see -wafer-mesh); -gpus picks the tiles a benchmark runs on.`)
var mi300xL2DirIssueWindow = flag.Int("mi300x-l2-dir-issue-window", 0,
	"MI300X L2 directory issue window in entries (0: platform default, 1: FIFO).")
var mi300xCUStart = flag.String("mi300x-cu-start", "",
	"MI300X initial CU per SE, 32 comma-separated integers in hardware XCD then SE order.")
var calibrationMode = flag.Bool("calibration-mode", false,
	"Enable empirical instruction fetch timing on MI300X and MI355X, and XCD start delays on MI300X. Requires -timing.")
var instructionTranslationProbe = flag.Bool("instruction-translation-probe", false,
	"Model CDNA code region lookup delays. Set to false to disable them in calibration mode.")
var mi300xXCDSkew = flag.Bool("mi300x-xcd-skew", false,
	"Model MI300X per-XCD first and reused queue delays. Set to false to disable them in calibration mode.")
var mi300xProfilerPass = flag.Bool("mi300x-profiler-pass", false,
	`Reproduce on the MI300X what a rocprofv3 PMC or ATT pass does between two
instrumented dispatches: cold instruction caches, the kernel's code dropped
from the L2s, empty TLBs, and a late first instruction read. Without it a
kernel keeps the cache and TLB contents of the kernels before it, as kernels
do that are timed by a kernel trace alone.`)
var waferMeshFlag = flag.String("wafer-mesh", "5x5",
	`Mesh shape of a waferscale GPU as WIDTHxHEIGHT. The host takes the centre
position, so a WxH mesh has W*H-1 GPU tiles (5x5: 24, 7x7: 48).`)

var verifyFlag = flag.Bool("verify", false, "Verify the emulation result.")
var memTracing = flag.Bool("trace-mem", false, "Generate memory trace")
var instCountReportFlag = flag.Bool("report-inst-count", false,
	"Report the number of instructions executed in each compute unit.")
var cacheLatencyReportFlag = flag.Bool("report-cache-latency", false,
	"Report the average cache latency.")
var cacheHitRateReportFlag = flag.Bool("report-cache-hit-rate", false,
	"Report the cache hit rate of each cache.")
var tlbHitRateReportFlag = flag.Bool("report-tlb-hit-rate", false,
	"Report the TLB hit rate of each TLB.")
var rdmaTransactionCountReportFlag = flag.Bool("report-rdma-transaction-count",
	false, "Report the number of transactions going through the RDMA engines.")
var dramTransactionCountReportFlag = flag.Bool("report-dram-transaction-count",
	false, "Report the number of transactions accessing the DRAMs.")
var gpuFlag = flag.String("gpus", "",
	`The GPUs to use, as IDs and ranges such as 1,3-5,8, or all for every tile
of a waferscale GPU. By default, GPU 1 is used.`)
var unifiedGPUFlag = flag.String("unified-gpus", "",
	`Run multi-GPU benchmark in a unified mode.
Use a format like -gpus, such as 1-4 or all. Cannot coexist with -gpus.`)
var useUnifiedMemoryFlag = flag.Bool("use-unified-memory", false,
	"Run benchmark with Unified Memory or not")
var reportKernelDispatches = flag.Bool("report-kernel-dispatches", false,
	"Record per-dispatch command-processor times and launch metadata in SQLite.")
var flushKernelDispatches = flag.Bool("flush-kernel-dispatches", false,
	"With -report-kernel-dispatches, commit each finished dispatch to SQLite before continuing.")
var reportWorkgroupPlacement = flag.Bool("report-workgroup-placement", false,
	"Record work-group coordinates and the receiving timing CU in SQLite.")
var reportAll = flag.Bool("report-all", false, "Report all metrics to the SQLite output file.")
var filenameFlag = flag.String("metric-file-name", "metrics",
	`Base name of the SQLite output file; .sqlite3 is appended. When the flag is
not given, the file is named akita_sim_<id>.sqlite3.`)
var magicMemoryCopy = flag.Bool("magic-memory-copy", false,
	`Copy data between the CPU and the global memory directly, in no time and
around the GPUs. With -timing the caches are not flushed for it, so it does not
see what a kernel wrote; see docs/page-migration.md.`)
var bufferLevelTraceDirFlag = flag.String("buffer-level-trace-dir", "",
	"The directory to dump the buffer level traces.")
var bufferLevelTracePeriodFlag = flag.Float64("buffer-level-trace-period", 0.0,
	"The period to dump the buffer level trace.")
var simdBusyTimeTracerFlag = flag.Bool("report-busy-time", false, "Report SIMD Unit's busy time")
var reportCPIStackFlag = flag.Bool("report-cpi-stack", false, "Report CPI stack")
var customPortForAkitaRTM = flag.Int("akitartm-port", 0,
	`Custom port to host AkitaRTM. A 4-digit or 5-digit port number is required. If 
this number is not given or a invalid number is given number, a random port 
will be used.`)
var disableAkitaRTM = flag.Bool("disable-rtm", false, "Disable the AkitaRTM monitoring portal")

var analyzerNameFlag = flag.String("analyzer-name", "",
	"The name of the analyzer to use.")

var analyzerPeriodFlag = flag.Float64("analyzer-period", 0.0,
	"The period to dump the analyzer results.")

var visTracing = flag.Bool("trace-vis", false,
	"Generate trace for visualization purposes.")
var visTracerDB = flag.String("trace-vis-db", "sqlite",
	"The database to store the visualization trace. Possible values are "+
		"sqlite, mysql, and csv.")
var visTracerDBFileName = flag.String("trace-vis-db-file", "",
	"The file name of the database to store the visualization trace. "+
		"Extension names are not required. "+
		"If not specified, a random file name will be used. "+
		"This flag does not work with Mysql db. When MySQL is used, "+
		"the database name is always randomly generated.")
var visTraceStartTime = flag.Float64("trace-vis-start", -1,
	"The starting time to collect visualization traces. A negative number "+
		"represents starting from the beginning.")
var visTraceEndTime = flag.Float64("trace-vis-end", -1,
	"The end time of collecting visualization traces. A negative number"+
		"means that the trace will be collected to the end of the simulation.")

const (
	gpuTypeR9Nano = "r9nano"
	gpuTypeMI300X = "mi300x"
	gpuTypeMI355X = "mi355x"
)

const r9NanoDeprecationWarning = "Warning: the R9 Nano timing model (-gpu=r9nano) is deprecated. " +
	"Use -arch=cdna3 -gpu=mi300x for new work."

// deprecationOutput receives the deprecation warnings. Tests replace it.
var deprecationOutput io.Writer = os.Stderr

var r9NanoWarningOnce = new(sync.Once)

// resolveTarget pairs the architecture with the GPU model, both as written on
// the command line, where an empty name is a flag left unset. An unset flag
// follows the other one, and MI300X with CDNA3 is the target when both are
// unset. Two set flags are taken as given.
func resolveTarget(archName, gpuType string) (arch.Type, string) {
	archName, gpuType = strings.ToLower(archName), strings.ToLower(gpuType)

	switch {
	case archName == "" && gpuType == "":
		return arch.CDNA3, gpuTypeMI300X
	case gpuType == "":
		archType := parseArch(archName)
		return archType, gpuTypeOf(archType)
	case archName == "":
		return archOf(gpuType), gpuType
	default:
		return parseArch(archName), gpuType
	}
}

func parseArch(name string) arch.Type {
	switch name {
	case "cdna4", "gfx950":
		return arch.CDNA4
	case "cdna3", "gfx942":
		return arch.CDNA3
	default:
		return arch.GCN3
	}
}

// gpuTypeOf names the GPU model that runs an architecture.
func gpuTypeOf(archType arch.Type) string {
	switch archType {
	case arch.CDNA4:
		return gpuTypeMI355X
	case arch.CDNA3:
		return gpuTypeMI300X
	default:
		return gpuTypeR9Nano
	}
}

// archOf names the architecture of a GPU model. The wafer-scale tiles are R9
// Nano-based, so they run GCN3, as does any model the timing platform does
// not know and builds as an R9 Nano.
func archOf(gpuType string) arch.Type {
	switch gpuType {
	case gpuTypeMI355X:
		return arch.CDNA4
	case gpuTypeMI300X:
		return arch.CDNA3
	default:
		return arch.GCN3
	}
}

// usesR9NanoTiming tells whether the timing platform builds R9 Nano GPUs,
// which it does for every model that is neither CDNA nor wafer-scale.
func (r Config) usesR9NanoTiming() bool {
	if !r.Timing {
		return false
	}
	if _, wafer := waferscale.ParseGPUType(r.GPUType); wafer {
		return false
	}

	return r.GPUType != gpuTypeMI300X && r.GPUType != gpuTypeMI355X
}

// warnDeprecatedTarget warns once per process about R9 Nano timing.
func (r Config) warnDeprecatedTarget() {
	if !r.usesR9NanoTiming() {
		return
	}

	r9NanoWarningOnce.Do(func() {
		_, _ = fmt.Fprintln(deprecationOutput, r9NanoDeprecationWarning)
	})
}

// flagIsSet distinguishes an explicit override, including false, from a default.
func flagIsSet(name string) bool {
	isSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			isSet = true
		}
	})

	return isSet
}

// parseFlag applies the runner flag to runner object
func (r *Config) parseFlag() *Config {
	r.parseSimulationFlags()
	r.parseGPUFlag()

	return r
}

func (r *Config) parseSimulationFlags() {
	if *parallelFlag {
		r.Parallel = true
	}

	if *verifyFlag {
		r.Verify = true
	}

	if *timingFlag {
		r.Timing = true
	}

	if *useUnifiedMemoryFlag {
		r.UseUnifiedMemory = true
	}

	r.ArchType, r.GPUType = resolveTarget(*archFlag, *gpuTypeFlag)
	r.MI300XL2DirIssueWindow = *mi300xL2DirIssueWindow
	r.MI300XProfilerPass = *mi300xProfilerPass
	r.parseCalibrationFlags()

	width, height, err := parseMeshShape(*waferMeshFlag)
	if err != nil {
		panic(err)
	}
	r.WaferMeshWidth, r.WaferMeshHeight = width, height
}

func (r *Config) parseCalibrationFlags() {
	mi300x := r.GPUType == gpuTypeMI300X
	if (*calibrationMode || *instructionTranslationProbe) &&
		(!r.Timing || (!mi300x && r.GPUType != gpuTypeMI355X)) {
		panic("-calibration-mode and -instruction-translation-probe require -timing on MI300X or MI355X")
	}
	if (*mi300xCUStart != "" || *mi300xXCDSkew) && (!mi300x || !r.Timing) {
		panic("-mi300x-cu-start and -mi300x-xcd-skew require -timing -gpu=mi300x")
	}
	if *mi300xCUStart != "" {
		r.MI300XCUStart = parseCUStart(*mi300xCUStart)
	}

	r.MI300XXCDSkew = *mi300xXCDSkew || (*calibrationMode && mi300x && !flagIsSet("mi300x-xcd-skew"))
	r.InstructionTranslationProbe = *instructionTranslationProbe ||
		(*calibrationMode && !flagIsSet("instruction-translation-probe"))
}

func parseCUStart(raw string) (starts [8][4]int) {
	values := strings.Split(raw, ",")
	if len(values) != len(starts)*len(starts[0]) {
		panic("-mi300x-cu-start requires 32 CU indices")
	}
	for i, s := range values {
		v, err := strconv.Atoi(s)
		if err != nil || v < 0 {
			panic("invalid CU index in -mi300x-cu-start")
		}
		starts[i/4][i%4] = v
	}
	return starts
}

// parseMeshShape parses a mesh shape written as WIDTHxHEIGHT, such as 7x7.
func parseMeshShape(shape string) (width, height int, err error) {
	w, h, found := strings.Cut(strings.ToLower(shape), "x")
	if found {
		width, err = strconv.Atoi(w)
	}
	if found && err == nil {
		height, err = strconv.Atoi(h)
	}
	if !found || err != nil || width < 1 || height < 1 {
		return 0, 0, fmt.Errorf("invalid -wafer-mesh %q: want WIDTHxHEIGHT, such as 7x7", shape)
	}

	return width, height, nil
}

func (r *Config) parseGPUFlag() {
	if *gpuFlag == "" && *unifiedGPUFlag == "" {
		r.GPUIDs = []int{1}
		return
	}

	if *gpuFlag != "" && *unifiedGPUFlag != "" {
		panic("cannot use -gpus and -unified-gpus together")
	}

	list := *gpuFlag
	if list == "" {
		list = *unifiedGPUFlag
	}

	// "all" names every tile of a wafer; other GPU types have no fixed
	// number of GPUs.
	numAll := 0
	if _, ok := waferscale.ParseGPUType(r.GPUType); ok {
		numAll = r.waferMesh().NumTiles()
	}

	gpuIDs, err := parseGPUList(list, numAll)
	if err != nil {
		panic(err)
	}

	r.GPUIDs = gpuIDs
}

// parseGPUList parses a list of GPU IDs, numbered from 1, the way a print
// dialog takes pages: IDs and ranges separated by commas, such as "1,3-5,8",
// or "all" for GPUs 1 to numAll. numAll is 0 when the GPU type has no fixed
// number of GPUs; then "all" is an error and IDs have no upper bound.
func parseGPUList(list string, numAll int) ([]int, error) {
	list = strings.TrimSpace(list)
	if strings.EqualFold(list, "all") {
		if numAll == 0 {
			return nil, errors.New(`"all" needs -gpu waferscale; list the GPUs instead, such as 1-4`)
		}

		ids := make([]int, numAll)
		for i := range ids {
			ids[i] = i + 1
		}

		return ids, nil
	}

	var ids []int
	seen := make(map[int]bool)
	for _, item := range strings.Split(list, ",") {
		first, last, err := parseGPURange(strings.TrimSpace(item))
		if err != nil {
			return nil, fmt.Errorf("invalid GPU list %q: %w", list, err)
		}
		if numAll != 0 && last > numAll {
			return nil, fmt.Errorf("invalid GPU list %q: the wafer has GPUs 1-%d", list, numAll)
		}

		for id := first; id <= last; id++ {
			if seen[id] {
				return nil, fmt.Errorf("invalid GPU list %q: GPU %d appears twice", list, id)
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}

	return ids, nil
}

// parseGPURange parses one item of a GPU list: an ID such as "3" or a range
// such as "1-4".
func parseGPURange(item string) (first, last int, err error) {
	low, high, isRange := strings.Cut(item, "-")
	first, err = strconv.Atoi(low)
	last = first
	if err == nil && isRange {
		last, err = strconv.Atoi(high)
	}
	if err != nil || first < 1 || last < first {
		return 0, 0, fmt.Errorf("%q is neither a GPU ID nor a range such as 1-4", item)
	}

	return first, last, nil
}
