package widememory

const guardWord uint32 = 0xbaadf00d

func (p Parameters) initialBuffers() ([]uint32, []uint32) {
	data := make([]uint32, p.payloadWords()+1)
	for i := range data[:len(data)-1] {
		data[i] = ^uint32(0)
		if p.Operation == "read" {
			data[i] = initialWord(i)
		}
	}
	output := make([]uint32, 64*p.NumWaves+1)
	data[len(data)-1], output[len(output)-1] = guardWord, guardWord
	return data, output
}

func (p Parameters) expectedBuffers() ([]uint32, []uint32) {
	data, out := p.initialBuffers()
	for tid := range 64 * p.NumWaves {
		if p.Sustained {
			out[tid] = p.sustainedResult(data, tid)
			continue
		}
		lane := tid % 64
		first := lane * p.Stride / 4
		if p.Operation == "write" {
			for component := range p.Width {
				data[first+component] = uint32(lane<<16 | component)
			}
			continue
		}
		out[tid] = uint32(p.Count) * data[first]
		for component := 1; component < p.Width; component++ {
			out[tid] += data[first+component]
		}
	}
	return data, out
}

func (p Parameters) sustainedResult(data []uint32, tid int) uint32 {
	span := p.layout()
	var sum uint32
	for slot := range 32 {
		base := ((tid/64)*span + (slot*1024)%span + (tid%64)*16) / 4
		for component := range 4 {
			if p.Operation == "write" {
				data[base+component] = uint32(tid<<8 | component)
				continue
			}
			// The first and last tuples share v4:v5, which the checksum omits.
			if (slot == 0 && component >= 2) || (slot == 31 && component < 2) {
				continue
			}
			sum += data[base+component]
		}
	}
	return sum
}
