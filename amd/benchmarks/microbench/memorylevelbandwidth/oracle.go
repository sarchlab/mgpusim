package memorylevelbandwidth

const (
	guardWord     uint32 = 0xbaadf00d
	untouchedWord uint32 = 0xffffffff
)

func inputWord(i int) uint32 { return 0x9e3779b9 ^ uint32(i) }

func storeWord(lane, component int) uint32 { return (0x5a5a0000 ^ uint32(lane<<2)) | uint32(component) }

// initialBuffers returns the data and checksum buffers the host uploads, each
// followed by guard words.
func (p Parameters) initialBuffers() (data, sums []uint32) {
	words := p.slabs() * slabWords
	data = make([]uint32, words+guardWords)
	for i := range words {
		data[i] = untouchedWord
		if p.Operation == "read" {
			data[i] = inputWord(i)
		}
	}
	sums = make([]uint32, p.waves()*64+guardWords)
	for i := range p.waves() * 64 {
		sums[i] = untouchedWord
	}
	for i := range guardWords {
		data[words+i], sums[p.waves()*64+i] = guardWord, guardWord
	}
	return data, sums
}

// expectedBuffers applies the kernel to the initial buffers. A store writes
// the lane's pattern over every slab the wave owns. A load sums, per lane, the
// last slab each of the burst destination slots received. A wave issues
// sweeps × count instructions; instruction k uses slot k mod burst and covers
// slab k mod count of the wave's range.
func (p Parameters) expectedBuffers() (data, sums []uint32) {
	data, sums = p.initialBuffers()
	for g := range p.waves() {
		start, count := p.waveRange(g)
		n := p.sweeps() * count
		for lane := range 64 {
			if p.Operation == "write" {
				for s := range count {
					base := (start+s)*slabWords + lane*4
					for j := range 4 {
						data[base+j] = storeWord(lane, j)
					}
				}
				continue
			}
			var sum uint32
			for slot := 0; slot < p.Burst && slot < n; slot++ {
				k := slot + (n-1-slot)/p.Burst*p.Burst
				base := (start+k%count)*slabWords + lane*4
				for j := range 4 {
					sum += data[base+j]
				}
			}
			sums[g*64+lane] = sum
		}
	}
	return data, sums
}
