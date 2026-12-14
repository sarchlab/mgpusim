package cdna3

import (
	"math"
	"math/bits"
)

// Keep the original value for FP32 instructions and exceptional products.
// Lower-precision inputs have at most ten fraction bits. Decode once per
// element with twelve fraction bits so each product has exactly 24.
type matrixElement struct {
	value    float32
	sig, exp int16
}

func splitElement(v float32, minExp int16) matrixElement {
	x := math.Float32bits(v)
	e := int16(x>>23&255) - 127
	m := int16((x & 0x7fffff) >> 11)
	if e == -127 {
		e = -126
	} else {
		m |= 1 << 12
	}
	// Restore the source format's subnormal exponent after expansion to FP32.
	if e < minExp {
		m >>= uint(minExp - e)
		e = minExp
	}
	if x>>31 != 0 {
		m = -m
	}
	return matrixElement{v, m, e}
}

// CDNA3 TR-FDPA and GTR-FDPA (arXiv:2511.10909, Algorithms 10–11;
// arXiv:2609.14845, Algorithms 1–2). Round once per block of eight
// products, or sixteen in FP8 with separate even and odd product groups.
func matrixDot(a, b []matrixElement, c float32, fp8 bool) float32 {
	stride := 1
	if fp8 {
		stride = 2
	}
	for k := 0; k < len(a); k += 8 * stride {
		dot, e, special := productGroup(a[k:], b[k:], stride)
		if fp8 {
			odd, oe, exception := productGroup(a[k+1:], b[k+1:], stride)
			common := max(e, oe)
			// Arithmetic shifts round the two signed sums toward -Inf.
			dot = dot>>uint(common-e) + odd>>uint(common-oe)
			e = common
			special += exception
		}
		if special != 0 {
			c += special
		} else {
			c = accumulateGroup(dot, e, c, fp8)
		}
	}
	return c
}

// Keep the largest exponent sum even if its products cancel. Individual
// products are truncated toward zero before summation, independent of C.
func productGroup(a, b []matrixElement, stride int) (dot int64, e int, special float32) {
	var products [8]int32
	var exponents [8]int
	e = -252
	for j := range 8 {
		x, y := a[j*stride], b[j*stride]
		p := int32(x.sig) * int32(y.sig)
		exp := int(x.exp + y.exp)
		// An individual BF16 product can overflow even when the sum is finite.
		if x.exp == 128 || y.exp == 128 || exp >= 127 {
			product := float32(x.value * y.value)
			if math.Float32bits(product)&0x7fffffff >= 0x7f800000 {
				special += product
				continue
			}
		}
		if p != 0 {
			products[j], exponents[j] = p, exp
			e = max(e, exp)
		}
	}
	for j, p := range products {
		shift := uint(e - exponents[j])
		if p < 0 {
			dot -= int64((-p) >> shift)
		} else {
			dot += int64(p >> shift)
		}
	}
	return dot, e, special
}

func accumulateGroup(dot int64, e int, c float32, fp8 bool) float32 {
	x := math.Float32bits(c)
	ec := int(x>>23&255) - 127
	if ec == 128 {
		return c
	}
	m := int64(x & 0x7fffff)
	if ec == -127 {
		ec = -126
	} else {
		m |= 1 << 23
	}
	if x>>31 != 0 {
		m = -m
	}
	// FP8 discards an accumulator shifted out of its 25-bit window.
	if fp8 && e-ec > 25 {
		m = 0
	}
	// Align the dot with 32 fractional bits and C with 24, rounding down.
	common := max(ec, e)
	alignedDot := (dot << 8) >> uint(common-e)
	alignedC := (m << 1) >> uint(common-ec)
	sum := alignedDot + (alignedC << 8)
	// Normalize to 31 fractional bits (including subnormal results), then
	// round to nearest even in FP32. The scaled integer is exact in FP64.
	mag := sum
	if mag < 0 {
		mag = -mag
	}
	drop := max(0, bits.Len64(uint64(mag))-32, -125-common)
	sum = sum >> drop << drop
	return float32(math.Ldexp(float64(sum), common-32))
}
