package librarydata

import (
	"bytes"
	"testing"
)

func TestGeneratedBytes(t *testing.T) {
	for dtype, want := range map[string][]byte{
		"fp8":  {0x38, 0x38, 0x32, 0xb8},
		"fp16": {0, 0x38, 0, 0x38, 0, 0x35, 0, 0xb8},
		"bf16": {0, 0x3f, 0, 0x3f, 0xa0, 0x3e, 0, 0xbf},
		"fp32": {0, 0, 0, 0x3f, 0, 0, 0, 0x3f, 0, 0, 0xa0, 0x3e, 0, 0, 0, 0xbf},
	} {
		if got := Input(dtype, 4, 1, 0); !bytes.Equal(got, want) {
			t.Errorf("%s got %x want %x", dtype, got, want)
		}
	}
	for _, dtype := range []string{"fp16", "fp32", "bf16", "fp64"} {
		data := Input(dtype, 128, 2, 0)
		for i := range 128 {
			if OutputValue(data[i*ByteWidth(dtype):], dtype) != float64(Value(i, 2)) {
				t.Fatal(dtype, i)
			}
		}
	}
}

func TestNormalizationWeights(t *testing.T) {
	for _, dtype := range []string{"fp16", "bf16"} {
		data := Input(dtype, 1024, 2, 1)
		for i := range 1024 {
			if OutputValue(data[2*i:], dtype) != 1+float64(Value(i, 2)) {
				t.Fatalf("bad %s weight %d", dtype, i)
			}
		}
	}
}
