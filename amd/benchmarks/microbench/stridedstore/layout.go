// Package stridedstore measures repeated gfx942 global dword stores by one work-group.
package stridedstore

import "fmt"

const (
	waveSize  = 64
	lineBytes = 128
	wordBytes = 4
	fillWord  = ^uint32(0)
)

// Parameters select a point in the native strided_store sweep.
type Parameters struct {
	NumWaves, LaneStrideBytes, WritesPerLane int
	WaveLayout, CachePolicy                  string
	Sweep                                    string
}

// Defaults returns the native benchmark's default parameters.
func Defaults() Parameters {
	return Parameters{
		Sweep: "bytes", NumWaves: 1, LaneStrideBytes: 4, WritesPerLane: 512, WaveLayout: "shared", CachePolicy: "T",
	}
}

// Validate rejects parameters outside GPU Benchmarks' native sweep.
func (p Parameters) Validate() error {
	switch p.NumWaves {
	case 1, 2, 4, 8, 16:
	default:
		return fmt.Errorf("unsupported wave count %d", p.NumWaves)
	}
	switch p.WritesPerLane {
	case 1, 8, 64, 512:
	default:
		return fmt.Errorf("unsupported writes per lane %d", p.WritesPerLane)
	}
	if p.Sweep == "page" {
		s := p.LaneStrideBytes
		if p.WaveLayout != "private" || s < 192<<10 || s > 2<<20 || s%128 != 0 ||
			(p.WritesPerLane != 64 && p.WritesPerLane != 512) {
			return fmt.Errorf("page sweep requires private waves, 128-byte-aligned stride " +
				"from 192 KiB to 2 MiB and 64 or 512 writes")
		}
	} else if p.Sweep == "bytes" || p.Sweep == "" {
		switch p.LaneStrideBytes {
		case 1024, 2048, 4096, 16384, 524288:
		default:
			s := p.LaneStrideBytes
			byteStride := s >= 0 && s <= 256 && s%wordBytes == 0
			lineStride := s >= lineBytes && s <= 256*lineBytes && s%lineBytes == 0
			if !byteStride && !lineStride {
				return fmt.Errorf("unsupported lane stride %d", p.LaneStrideBytes)
			}
		}
	} else {
		return fmt.Errorf("unsupported sweep %q", p.Sweep)
	}
	if p.WaveLayout != "shared" && p.WaveLayout != "private" {
		return fmt.Errorf("unsupported wave layout %q", p.WaveLayout)
	}
	if p.CachePolicy != "T" && p.CachePolicy != "NT" {
		return fmt.Errorf("unsupported cache policy %q", p.CachePolicy)
	}
	return nil
}

func (p Parameters) span() int { return (waveSize-1)*p.LaneStrideBytes + wordBytes }

func (p Parameters) pitch() int {
	if p.WaveLayout == "shared" {
		return 0
	}
	return (p.span() + lineBytes - 1) / lineBytes * lineBytes
}

func (p Parameters) size() int { return (p.NumWaves-1)*p.pitch() + p.span() }

// verifyWords also checks the fill between lanes and in private-wave padding.
func (p Parameters) verifyWords(offset int, words []uint32) error {
	pitch := p.pitch()
	for i, got := range words {
		addr := offset + i*wordBytes
		inWave := addr
		if pitch != 0 {
			inWave %= pitch
		}
		want := fillWord
		if p.LaneStrideBytes == 0 && inWave == 0 {
			// All lanes race on this dword. Any lane of the last round can win.
			if got>>16 < waveSize && got&0xffff == uint32(p.WritesPerLane-1) {
				continue
			}
			return fmt.Errorf("invalid broadcast result at byte %d: %#08x", addr, got)
		}
		if p.LaneStrideBytes > 0 && inWave < p.span() && inWave%p.LaneStrideBytes == 0 {
			lane := inWave / p.LaneStrideBytes
			want = uint32(lane<<16 | (p.WritesPerLane - 1))
		}
		if got != want {
			return fmt.Errorf("byte %d: got %#08x, expected %#08x", addr, got, want)
		}
	}
	return nil
}
