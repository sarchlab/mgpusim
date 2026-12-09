package globalmemoryconcurrency

import "testing"

func TestOverwriteStatus(t *testing.T) {
	for _, state := range []string{"gpu_written", "swept"} {
		t.Run(state, func(t *testing.T) {
			p := OverwriteParameters{PayloadMiB: 48, Grid: "fixed8", InitialState: state, CopyTarget: "same"}
			prep, _ := streamGeometry(48<<20, "cfd5")
			sweep, _ := streamGeometry(sweepBytes, "cfd5")
			firstProbe := prep.groups + sweep.groups
			words := make([]uint32, (firstProbe+2*8)*statusWordsPerGroup)
			for start := 0; start < len(words); start += statusWordsPerGroup {
				active := 4
				if state == "gpu_written" && start >= prep.groups*statusWordsPerGroup && start < firstProbe*statusWordsPerGroup {
					active = 0
				}
				for j := active; j < statusWordsPerGroup; j++ {
					words[start+j] = sentinel
				}
			}
			if err := p.checkStatus(words); err != nil {
				t.Fatal(err)
			}
			for _, idx := range []int{(firstProbe + 8) * statusWordsPerGroup, prep.groups * statusWordsPerGroup, 4} {
				words[idx] ^= 1
				if p.checkStatus(words) == nil {
					t.Errorf("corrupt status word %d passed", idx)
				}
				words[idx] ^= 1
			}
		})
	}
}
