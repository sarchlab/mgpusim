package emptykernel

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
)

func TestSingleLaunchImageAfterRestore(t *testing.T) {
	for _, tt := range []struct {
		name  string
		hip   bool
		image []byte
	}{
		{"HIP", true, cdna3SequenceHSACOBytes},
		{"legacy", false, cdna3HSACOBytes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := &Benchmark{State: &State{Arch: arch.CDNA3, HIPImage: tt.hip}}
			b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)
			b.loadProgram()
			want := sha256.Sum256(tt.image)
			if b.kernels[0].SourceSHA256 != want {
				t.Fatal("wrong single-launch source image")
			}
			var buf bytes.Buffer
			if err := b.SaveCheckpoint(&buf); err != nil {
				t.Fatal(err)
			}
			b.HIPImage = !tt.hip
			b.loadProgram()
			if b.kernels[0].SourceSHA256 == want {
				t.Fatal("expected distinct source images")
			}
			if err := b.LoadCheckpoint(&buf); err != nil {
				t.Fatal(err)
			}
			if b.HIPImage != tt.hip || b.kernels[0].SourceSHA256 != want {
				t.Fatal("source image changed after checkpoint")
			}
		})
	}
}
