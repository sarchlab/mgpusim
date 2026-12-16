// Package aes implements the AES benchmark form Hetero-Mark.
package aes

import (
	"crypto/aes"
	// embed hsaco files
	_ "embed"
	"fmt"
	"log"
	"math/rand"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

var expandedKey = []uint32{
	0x00010203, 0x04050607,
	0x08090a0b, 0x0c0d0e0f,
	0x10111213, 0x14151617,
	0x18191a1b, 0x1c1d1e1f,
	0xa573c29f, 0xa176c498,
	0xa97fce93, 0xa572c09c,
	0x1651a8cd, 0x0244beda,
	0x1a5da4c1, 0x0640bade,
	0xae87dff0, 0x0ff11b68,
	0xa68ed5fb, 0x03fc1567,
	0x6de1f148, 0x6fa54f92,
	0x75f8eb53, 0x73b8518d,
	0xc656827f, 0xc9a79917,
	0x6f294cec, 0x6cd5598b,
	0x3de23a75, 0x524775e7,
	0x27bf9eb4, 0x5407cf39,
	0x0bdc905f, 0xc27b0948,
	0xad5245a4, 0xc1871c2f,
	0x45f5a660, 0x17b2d387,
	0x300d4d33, 0x640a820a,
	0x7ccff71c, 0xbeb4fe54,
	0x13e6bbf0, 0xd261a7df,
	0xf01afafe, 0xe7a82979,
	0xd7a5644a, 0xb3afe640,
	0x2541fe71, 0x9bf50025,
	0x8813bbd5, 0x5a721c0a,
	0x4e5a6699, 0xa9f24fe0,
	0x7e572baa, 0xcdf8cdea,
	0x24fc79cc, 0xbf0979e9,
	0x371ac23c, 0x6d68de36}

var s = []uint8{
	0x63, 0x7c, 0x77, 0x7b, 0xf2, 0x6b, 0x6f, 0xc5, 0x30, 0x01, 0x67, 0x2b, 0xfe, 0xd7, 0xab, 0x76,
	0xca, 0x82, 0xc9, 0x7d, 0xfa, 0x59, 0x47, 0xf0, 0xad, 0xd4, 0xa2, 0xaf, 0x9c, 0xa4, 0x72, 0xc0,
	0xb7, 0xfd, 0x93, 0x26, 0x36, 0x3f, 0xf7, 0xcc, 0x34, 0xa5, 0xe5, 0xf1, 0x71, 0xd8, 0x31, 0x15,
	0x04, 0xc7, 0x23, 0xc3, 0x18, 0x96, 0x05, 0x9a, 0x07, 0x12, 0x80, 0xe2, 0xeb, 0x27, 0xb2, 0x75,
	0x09, 0x83, 0x2c, 0x1a, 0x1b, 0x6e, 0x5a, 0xa0, 0x52, 0x3b, 0xd6, 0xb3, 0x29, 0xe3, 0x2f, 0x84,
	0x53, 0xd1, 0x00, 0xed, 0x20, 0xfc, 0xb1, 0x5b, 0x6a, 0xcb, 0xbe, 0x39, 0x4a, 0x4c, 0x58, 0xcf,
	0xd0, 0xef, 0xaa, 0xfb, 0x43, 0x4d, 0x33, 0x85, 0x45, 0xf9, 0x02, 0x7f, 0x50, 0x3c, 0x9f, 0xa8,
	0x51, 0xa3, 0x40, 0x8f, 0x92, 0x9d, 0x38, 0xf5, 0xbc, 0xb6, 0xda, 0x21, 0x10, 0xff, 0xf3, 0xd2,
	0xcd, 0x0c, 0x13, 0xec, 0x5f, 0x97, 0x44, 0x17, 0xc4, 0xa7, 0x7e, 0x3d, 0x64, 0x5d, 0x19, 0x73,
	0x60, 0x81, 0x4f, 0xdc, 0x22, 0x2a, 0x90, 0x88, 0x46, 0xee, 0xb8, 0x14, 0xde, 0x5e, 0x0b, 0xdb,
	0xe0, 0x32, 0x3a, 0x0a, 0x49, 0x06, 0x24, 0x5c, 0xc2, 0xd3, 0xac, 0x62, 0x91, 0x95, 0xe4, 0x79,
	0xe7, 0xc8, 0x37, 0x6d, 0x8d, 0xd5, 0x4e, 0xa9, 0x6c, 0x56, 0xf4, 0xea, 0x65, 0x7a, 0xae, 0x08,
	0xba, 0x78, 0x25, 0x2e, 0x1c, 0xa6, 0xb4, 0xc6, 0xe8, 0xdd, 0x74, 0x1f, 0x4b, 0xbd, 0x8b, 0x8a,
	0x70, 0x3e, 0xb5, 0x66, 0x48, 0x03, 0xf6, 0x0e, 0x61, 0x35, 0x57, 0xb9, 0x86, 0xc1, 0x1d, 0x9e,
	0xe1, 0xf8, 0x98, 0x11, 0x69, 0xd9, 0x8e, 0x94, 0x9b, 0x1e, 0x87, 0xe9, 0xce, 0x55, 0x28, 0xdf,
	0x8c, 0xa1, 0x89, 0x0d, 0xbf, 0xe6, 0x42, 0x68, 0x41, 0x99, 0x2d, 0x0f, 0xb0, 0x54, 0xbb, 0x16,
}

// KernelArgs defines kernel arguments for GCN3
type KernelArgs struct {
	Input               gpuruntime.Ptr
	ExpandedKey         gpuruntime.Ptr
	S                   gpuruntime.Ptr
	HiddenGlobalOffsetX int64
	HiddenGlobalOffsetY int64
	HiddenGlobalOffsetZ int64
}

// CDNA3KernelArgs defines kernel arguments for CDNA3 architecture (GFX942)
type CDNA3KernelArgs struct {
	Input               gpuruntime.Ptr
	ExpandedKey         gpuruntime.Ptr
	S                   gpuruntime.Ptr
	HiddenBlockCountX   uint32
	HiddenBlockCountY   uint32
	HiddenBlockCountZ   uint32
	HiddenGroupSizeX    uint16
	HiddenGroupSizeY    uint16
	HiddenGroupSizeZ    uint16
	HiddenRemainderX    uint16
	HiddenRemainderY    uint16
	HiddenRemainderZ    uint16
	Pad0                [16]byte
	HiddenGlobalOffsetX int64
	HiddenGlobalOffsetY int64
	HiddenGlobalOffsetZ int64
	HiddenGridDims      uint16
	Pad1                [190]byte
}

type v11KernelArgs struct {
	Data, RoundKeys gpuruntime.Ptr
	Blocks          int32
	_               uint32
	Launch          benchmarks.GFX942LaunchDimensions
}

// Benchmark defines a benchmark
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	hsaco *insts.KernelCodeObject
}

// NewBenchmark returns a benchmark
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = b.rt.Init()
	return b
}

// SelectGPU select GPU
func (b *Benchmark) SelectGPU(gpuIDs []int) {
	b.Gpus = gpuIDs
	b.GExpandedKey = make([]gpuruntime.Ptr, len(gpuIDs))
	b.GS = make([]gpuruntime.Ptr, len(gpuIDs))
}

// SetUnifiedMemory uses Unified Memory
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

//go:embed kernels.hsaco
var gcn3HSACOBytes []byte

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

func (b *Benchmark) loadProgram() {
	if b.usesNativeAES() {
		program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
		b.hsaco = program.LoadReadOnly("aes256_encrypt_kernel", "_Z21aes256_encrypt_kernelPhPKhi")
		return
	}
	if b.Arch == arch.CDNA4 {
		panic("CDNA4 AES requires a single GPU")
	}
	image := gcn3HSACOBytes
	if b.Arch == arch.CDNA3 {
		image = cdna3HSACOBytes
	}
	b.hsaco = insts.LoadKernelCodeObjectFromBytes(image, "Encrypt")
}

func (b *Benchmark) usesNativeAES() bool {
	return b.Arch.IsCDNA() && len(b.Gpus) == 1
}

func expandKey(key []byte) []byte {
	roundKeys := make([]byte, 240)
	copy(roundKeys, key)
	rcon := byte(1)
	for i := 32; i < len(roundKeys); i += 4 {
		word := [4]byte{roundKeys[i-4], roundKeys[i-3], roundKeys[i-2], roundKeys[i-1]}
		switch i % 32 {
		case 0:
			word = [4]byte{s[word[1]] ^ rcon, s[word[2]], s[word[3]], s[word[0]]}
			rcon <<= 1
		case 16:
			for j, value := range word {
				word[j] = s[value]
			}
		}
		for j, value := range word {
			roundKeys[i+j] = roundKeys[i+j-32] ^ value
		}
	}
	return roundKeys
}

func (b *Benchmark) initNativeAES() {
	if b.Length < 16 || b.Length%16 != 0 {
		panic("AES input must contain at least one complete 16-byte block")
	}
	b.Key = make([]byte, 32)
	for i := range b.Key {
		b.Key[i] = byte(i*0x13 + 0x37)
	}
	b.Input = make([]byte, b.Length)
	for i := range b.Input {
		b.Input[i] = byte(i)
	}
	roundKeys := expandKey(b.Key)
	alloc := b.rt.AllocateMemory
	if b.UseUnifiedMemory {
		alloc = b.rt.AllocateUnifiedMemory
	}
	b.GInput = alloc(b.Context, uint64(b.Length))
	b.GExpandedKey[0] = alloc(b.Context, uint64(len(roundKeys)))
	b.Upload(b.rt, b.Queue, b.GExpandedKey[0], roundKeys)
	b.Upload(b.rt, b.Queue, b.GInput, b.Input)
}

func (b *Benchmark) initMem() {
	if b.usesNativeAES() {
		b.initNativeAES()
		return
	}
	b.Key = []byte{
		0, 1, 2, 3, 4, 5, 6, 7,
		8, 9, 10, 11, 12, 13, 14, 15,
		16, 17, 18, 19, 20, 21, 22, 23,
		24, 25, 26, 27, 28, 29, 30, 31,
	}
	b.ExpandedKey = expandedKey
	b.S = s

	// Use a local random source so the input is reproducible. The global
	// generator is seeded randomly at startup (rand.Seed is a no-op since
	// Go 1.24), which made this benchmark's input differ on every run.
	rng := rand.New(rand.NewSource(1))
	b.Input = make([]byte, b.Length)
	for i := 0; i < b.Length; i++ {
		b.Input[i] = byte(rng.Uint32())
		//b.input[i] = byte(i)
		// b.input[i] = 0
	}

	if b.UseUnifiedMemory {
		b.GInput = b.rt.AllocateUnifiedMemory(b.Context, uint64(b.Length))
	} else {
		b.GInput = b.rt.AllocateMemory(b.Context, uint64(b.Length))
		b.rt.Distribute(b.Context, b.GInput, uint64(b.Length), b.Gpus)
	}

	for i, gpu := range b.Gpus {
		b.rt.SelectGPU(b.Context, gpu)
		if b.UseUnifiedMemory {
			b.GExpandedKey[i] = b.rt.AllocateUnifiedMemory(
				b.Context, uint64(len(b.ExpandedKey)*4))
			b.GS[i] = b.rt.AllocateUnifiedMemory(b.Context, uint64(len(b.S)))
		} else {
			b.GExpandedKey[i] = b.rt.AllocateMemory(
				b.Context, uint64(len(b.ExpandedKey)*4))
			b.GS[i] = b.rt.AllocateMemory(b.Context, uint64(len(b.S)))
		}

		b.Upload(b.rt, b.Queue, b.GExpandedKey[i], b.ExpandedKey)
		b.Upload(b.rt, b.Queue, b.GS[i], b.S)
	}

	b.Upload(b.rt, b.Queue, b.GInput, b.Input)
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) setup() {
	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	b.loadProgram()
	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.initMem()
}

func (b *Benchmark) enqueueNativeAES() {
	block := b.BlockSize
	if block == 0 {
		block = 256
	}
	if block < 1 || block > 1024 {
		panic("AES block size must be between 1 and 1024")
	}
	blocks := b.Length / 16
	grid := [3]uint32{uint32((blocks + block - 1) / block * block), 1, 1}
	group := [3]uint16{uint16(block), 1, 1}
	args := v11KernelArgs{Data: b.GInput, RoundKeys: b.GExpandedKey[0], Blocks: int32(blocks),
		Launch: benchmarks.NewGFX942LaunchDimensions(grid, group)}
	b.rt.EnqueueLaunchKernel(b.Queue, b.hsaco, grid, group, &args)
}

// LaunchKernel launches kernel
func (b *Benchmark) LaunchKernel() {
	if b.usesNativeAES() {
		b.enqueueNativeAES()
		return
	}

	queues := make([]gpuruntime.CommandQueue, len(b.Gpus))
	numWi := b.Length / 16
	localSize := [3]uint16{64, 1, 1}

	for i, gpu := range b.Gpus {
		b.rt.SelectGPU(b.Context, gpu)
		queues[i] = b.rt.CreateCommandQueue(b.Context)

		globalSizeX := uint32(numWi / len(b.Gpus))
		globalSize := [3]uint32{globalSizeX, 1, 1}

		if b.Arch == arch.CDNA3 {
			kernArg := CDNA3KernelArgs{
				Input:               b.GInput,
				ExpandedKey:         b.GExpandedKey[i],
				S:                   b.GS[i],
				HiddenBlockCountX:   globalSizeX / uint32(localSize[0]),
				HiddenBlockCountY:   1,
				HiddenBlockCountZ:   1,
				HiddenGroupSizeX:    localSize[0],
				HiddenGroupSizeY:    localSize[1],
				HiddenGroupSizeZ:    localSize[2],
				HiddenRemainderX:    uint16(globalSizeX % uint32(localSize[0])),
				HiddenRemainderY:    0,
				HiddenRemainderZ:    0,
				HiddenGlobalOffsetX: int64(i * numWi / len(b.Gpus)),
				HiddenGlobalOffsetY: 0,
				HiddenGlobalOffsetZ: 0,
				HiddenGridDims:      1,
			}
			b.rt.EnqueueLaunchKernel(
				queues[i],
				b.hsaco,
				globalSize,
				localSize,
				&kernArg)
		} else {
			kernArg := KernelArgs{
				Input:               b.GInput,
				ExpandedKey:         b.GExpandedKey[i],
				S:                   b.GS[i],
				HiddenGlobalOffsetX: int64(i * numWi / len(b.Gpus)),
				HiddenGlobalOffsetY: 0,
				HiddenGlobalOffsetZ: 0,
			}
			b.rt.EnqueueLaunchKernel(
				queues[i],
				b.hsaco,
				globalSize,
				localSize,
				&kernArg)
		}
	}
}

// Verify verifies
func (b *Benchmark) verify() error {
	gpuOutput := make([]byte, b.Length)
	if err := benchmarks.Read(b.rt, b.Readback, gpuOutput); err != nil {
		return err
	}

	cpuOutput := b.cpuEncrypt()

	for i := 0; i < b.Length; i++ {
		if cpuOutput[i] != gpuOutput[i] {
			return fmt.Errorf("Mismatch at position %d: should be %02x but get %02x",
				i, cpuOutput[i], gpuOutput[i])
		}
	}

	log.Printf("\nPassed!\n")

	return nil
}

func (b *Benchmark) cpuEncrypt() []byte {
	cpuOutput := make([]byte, b.Length)
	cipherBlock, err := aes.NewCipher(b.Key)
	if err != nil {
		panic(err)
	}
	for i := 0; i < b.Length/16; i++ {
		cipherBlock.Encrypt(cpuOutput[i*16:], b.Input[i*16:])
	}
	return cpuOutput
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}

	switch b.Phase {
	case 0:
		b.setup()
		b.Phase = 1
	case 1:
		b.LaunchKernel()
		b.Phase = 2
	case 2:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.Readback = benchmarks.Download(b.rt, b.Queue, b.GInput, b.Length)
		b.Phase = 3
	case 3:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
