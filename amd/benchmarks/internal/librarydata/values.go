// Package librarydata encodes the deterministic GPU Benchmarks Tier 3 inputs.
package librarydata

import (
	"encoding/binary"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/bitops"
)

// Hash mixes the flat physical index across batches using uint32 arithmetic.
func Hash(i int, seed uint32) uint32 {
	x := uint32(i) + seed
	x = (x ^ (x >> 16)) * 0x7feb352d
	x = (x ^ (x >> 15)) * 0x846ca68b
	return x ^ (x >> 16)
}

// Value returns exact multiples of 1/16 in [-0.5, 0.5].
func Value(i int, seed uint32) float32 {
	return float32(int(Hash(i, seed)%17)-8) / 16
}

// Input builds the tensors with offset 0 for ordinary operands or 1 for normalization weights.
func Input(dtype string, elements int, seed uint32, offset float32) []byte {
	return ScaledInput(dtype, elements, seed, 1, offset)
}

// ScaledInput changes the amplitude before adding the operand offset.
func ScaledInput(dtype string, elements int, seed uint32, scale, offset float32) []byte {
	// A tiny table avoids repeating the conversion on large matrices.
	var table [17][8]byte
	for i := range table {
		f := offset + scale*float32(i-8)/16
		bits := math.Float32bits(f)
		switch dtype {
		case "fp64":
			binary.LittleEndian.PutUint64(table[i][:], math.Float64bits(float64(f)))
		case "fp32":
			binary.LittleEndian.PutUint32(table[i][:], bits)
		case "bf16":
			binary.LittleEndian.PutUint16(table[i][:], uint16(bits>>16))
		case "fp16":
			binary.LittleEndian.PutUint16(table[i][:], bitops.Float64ToFloat16(float64(f)))
		case "fp8":
			// gfx942 E4M3 FNUZ has exponent bias 8 and one zero.
			if f != 0 {
				table[i][0] = byte(bits>>24&0x80 | ((bits>>23)-119)&15<<3 | bits>>20&7)
			}
		}
	}
	width := ByteWidth(dtype)
	out := make([]byte, elements*width)
	for i := range elements {
		idx := int(Value(i, seed)*16) + 8
		copy(out[i*width:], table[idx][:width])
	}
	return out
}

// OutputValue widens one FP16, BF16, FP32 or FP64 output for comparison.
func OutputValue(data []byte, dtype string) float64 {
	switch dtype {
	case "fp64":
		return math.Float64frombits(binary.LittleEndian.Uint64(data))
	case "fp32":
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))
	case "bf16":
		return float64(math.Float32frombits(uint32(binary.LittleEndian.Uint16(data)) << 16))
	}
	h := binary.LittleEndian.Uint16(data)
	sign := 1.
	if h&0x8000 != 0 {
		sign = -1
	}
	exp := int(h >> 10 & 31)
	frac := float64(h & 1023)
	switch exp {
	case 0:
		return sign * math.Ldexp(frac, -24)
	case 31:
		return math.NaN() // reject infinities and NaNs
	default:
		return sign * math.Ldexp(1024+frac, exp-25)
	}
}

// ByteWidth returns the storage width of a library element.
func ByteWidth(dtype string) int {
	switch dtype {
	case "fp64":
		return 8
	case "fp8":
		return 1
	case "fp16", "bf16":
		return 2
	case "fp32":
		return 4
	default:
		panic("unknown library element type")
	}
}
