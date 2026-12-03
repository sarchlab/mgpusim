package platform

import (
	"fmt"
	"strings"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/nvidia/driver"
	"github.com/sarchlab/mgpusim/v5/nvidia/gpu"
	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

// Platform is a driver plus the GPUs it controls.
type Platform struct {
	Driver  *driver.Driver
	Devices []*gpu.GPUController
}

// Device describes a GPU model that the simulator can build.
type Device struct {
	Name string
	// Freq is the core clock. All components run at this clock.
	Freq timing.Freq
	// LaunchOverheadLatency is the number of cycles between two kernel
	// launches.
	LaunchOverheadLatency uint64
	GPU                   gpu.Config
}

// H100 returns the configuration of an NVIDIA H100 (PCIe) GPU.
//
// Thread block dispatch: the GPU sends up to CWDIssueWidth (8) blocks, then
// waits GPU2SMThreadBlockAllocationLatency (7) cycles, which with the 0.1-cycle
// per-block intake (GPUReceiveCTALatencyUnit) gives 1.1 cycles per block. On
// H100 PCIe, empty_kernel at 1M-2M blocks of 32-256 threads measures
// 1.14-1.18 cycles per block (event time slope at 1755 MHz).
//
// Memory latency is fitted to gpu_benchmarks' tier1 cache_latency (a
// single-lane dependent pointer chase) on H100 PCIe at 1755 MHz: about 44
// cycles per access while the chain fits in L1 (up to 192 KiB, 78 at 224 KiB),
// 269 in L2 (2-16 MiB), 490-535 for 32-48 MiB and 658 from DRAM (64-256 MiB).
// The L1 is shared by the SM's four SMSPs; 224 KiB with 64 ways reproduces
// where the L1 runs out. The L2 has two partitions: an SM's near partition
// (10 near banks, 25 MB) keeps a copy of what its SMs use, and misses to the
// 20 home banks (50 MB) L2FarLatency cycles further away, which is the
// 24-48 MiB step. DRAMLatency is what is left of the 658 cycles once the
// two L2 levels are passed. Of each L2 latency only L2ArrayLatency cycles
// are spent in the bank (and hold the line); the rest is a delay line on the
// way to it, so writes from different warps to one line overlap as on the
// hardware instead of waiting 240 cycles for each other.
//
// Bandwidth: global accesses are split into one request per 128-byte line
// they touch (see smsp.MemReqsPerCycle), and 10 DRAM channels deliver one
// line per DRAM cycle each. DRAMFreq is fitted to gpu_benchmarks' shoc_triad
// (cold cache): the 6.3M-element kernel takes 52 us more than the
// 196608-element one, 1.4 TB/s for its reads and writes. Writes mostly stay
// in the simulated L2 within a kernel, so the fitted line rate (0.97 TB/s)
// also stands for the write-back traffic and DRAM inefficiency.
func H100() Device {
	return Device{
		Name:                  "H100",
		Freq:                  1755 * timing.MHz,
		LaunchOverheadLatency: 2000,
		GPU: gpu.Config{
			NumSMs:                             114,
			NumSMSPsPerSM:                      4,
			L2CacheSize:                        50 * mem.MB,
			L1CacheSize:                        224 * mem.KB,
			L1CacheWays:                        64,
			NumMemoryBanks:                     20,
			L2Partitions:                       2,
			L2MSHREntries:                      256,
			Log2CacheLineSize:                  7,
			L2BankLatency:                      240,
			L2FarLatency:                       320,
			L2ArrayLatency:                     20,
			NumDRAMChannels:                    10,
			DRAMFreq:                           760 * timing.MHz,
			DRAMLatency:                        47,
			SMThreadCapacity:                   2048,
			MaxCTAPerSM:                        16,
			GPU2SMThreadBlockAllocationLatency: 7,
			SMReceiveGPULatency:                5,
			GPUReceiveCTALatencyUnit:           0.10,
			CWDIssueWidth:                      8,
			SMResponseHandleWidth:              8,
			SMSPResponseHandleWidth:            8,
			MemResponseHandleWidth:             8,
		},
	}
}

// A100 returns the configuration of an NVIDIA A100 GPU.
func A100() Device {
	d := H100()
	d.Name = "A100"
	d.Freq = 1410 * timing.MHz
	d.GPU.NumSMs = 108
	d.GPU.L2CacheSize = 40 * mem.MB

	return d
}

// DeviceByName returns the configuration of the named GPU model.
func DeviceByName(name string) (Device, error) {
	switch strings.ToUpper(name) {
	case "H100":
		return H100(), nil
	case "A100":
		return A100(), nil
	default:
		return Device{}, fmt.Errorf("unknown device %q, expect H100 or A100",
			name)
	}
}

// Build creates a platform with one GPU of the given model.
func Build(registrar modeling.Simulation, device Device) *Platform {
	p := &Platform{}
	traces := trace.NewStore(registrar, "Traces")
	const gpuName = "GPU[0]"

	p.Driver = driver.MakeBuilder().WithTraceStore(traces).
		WithSimulation(registrar).
		WithFreq(device.Freq).
		WithLaunchOverheadLatency(device.LaunchOverheadLatency).
		WithDevices([]driver.DevicePeer{{Name: gpuName, Port: gpuName + ".ToDriver"}}).
		Build("Driver")

	g := gpu.MakeBuilder().WithTraceStore(traces).
		WithSimulation(registrar).
		WithFreq(device.Freq).
		WithConfig(device.GPU).
		WithDriverRemotePort(p.Driver.Ports.ToDevices.AsRemote()).
		Build(gpuName)
	p.Driver.RegisterGPU(g)
	p.Devices = append(p.Devices, g)

	return p
}
