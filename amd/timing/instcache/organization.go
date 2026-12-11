// Package instcache models the instruction cache of an MI300X shader array:
// which lines it holds, where it puts them and which lines it reads ahead.
//
// The MI300X instruction-cache counters are an exact function of the fetch
// sequence: SQC_ICACHE_MISSES and SQC_TC_INST_REQ repeat to the last count
// across captures, also when most fetches miss. Organization is the layout
// and policy that explains them (replay_test.go replays the chase kernels'
// fetch sequences against the counters):
//
//   - 64-byte lines in 256 sets of 4 ways. Sequential code just over the
//     capacity re-reads about five lines per pass for every line over it, one
//     five-line conflict set in four ways; eight ways would re-read nine.
//   - The set is the line number folded with the 4 KiB page number. Contiguous
//     code fills every set evenly, and code regions a power of two apart, which
//     a plain modulo index stacks on the same sets, spread over them.
//   - The least recently used line of a set is replaced.
//   - Every fetch of a line keeps the 16 lines after it resident, up to the end
//     of its 4 KiB page: it reads the ones that are absent and refreshes the
//     ones that are there.
package instcache

import (
	"errors"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/vm"
)

// Organization is the geometry, set index and read-ahead of an instruction cache.
type Organization struct {
	// Log2BlockSize is the log2 of the line size in bytes.
	Log2BlockSize uint64 `json:"log2_block_size"`
	NumSets       int    `json:"num_sets"`
	NumWays       int    `json:"num_ways"`
	// IndexFoldShift folds the upper bits of the line number into the set
	// index: set = (line ^ line>>IndexFoldShift) mod NumSets. With 64-byte
	// lines, 6 folds in the 4 KiB page number. Zero indexes by line mod NumSets.
	IndexFoldShift uint64 `json:"index_fold_shift"`
	// ReadAheadLines is the number of lines after a fetched line that the
	// cache keeps resident. Zero reads nothing ahead.
	ReadAheadLines int `json:"read_ahead_lines"`
	// ReadAheadPageBytes bounds the read-ahead: it does not pass a multiple of
	// this many bytes. Zero leaves it unbounded.
	ReadAheadPageBytes uint64 `json:"read_ahead_page_bytes"`
}

// MI300X returns the organization of the MI300X instruction cache.
func MI300X() Organization {
	return Organization{
		Log2BlockSize:      6,
		NumSets:            256,
		NumWays:            4,
		IndexFoldShift:     6,
		ReadAheadLines:     16,
		ReadAheadPageBytes: 4096,
	}
}

// Validate reports a geometry or read-ahead setting that the model cannot use.
func (o Organization) Validate() error {
	switch {
	case o.Log2BlockSize >= 32:
		return errors.New("instcache: line size too large")
	case o.NumSets < 1 || o.NumWays < 1:
		return errors.New("instcache: needs at least one set and one way")
	case o.IndexFoldShift >= 64:
		return errors.New("instcache: index fold shift out of range")
	case o.ReadAheadLines < 0:
		return errors.New("instcache: negative read-ahead")
	case o.ReadAheadPageBytes%o.LineBytes() != 0:
		return errors.New("instcache: read-ahead page is not a multiple of the line size")
	}

	return nil
}

// LineBytes is the size of a line in bytes.
func (o Organization) LineBytes() uint64 { return 1 << o.Log2BlockSize }

// ByteSize is the capacity of the cache in bytes.
func (o Organization) ByteSize() uint64 {
	return uint64(o.NumSets) * uint64(o.NumWays) << o.Log2BlockSize
}

// LineOf returns the address of the line that holds addr.
func (o Organization) LineOf(addr uint64) uint64 {
	return addr >> o.Log2BlockSize << o.Log2BlockSize
}

// SetID returns the set of the line at address line.
func (o Organization) SetID(line uint64) int {
	n := line >> o.Log2BlockSize
	if o.IndexFoldShift > 0 {
		n ^= n >> o.IndexFoldShift
	}

	return int(n % uint64(o.NumSets))
}

// ReadAhead returns the lines that a fetch of the line at address line keeps
// resident: the addresses first, first+LineBytes, ... below end.
func (o Organization) ReadAhead(line uint64) (first, end uint64) {
	first = line + o.LineBytes()
	end = first + uint64(o.ReadAheadLines)<<o.Log2BlockSize
	if page := o.ReadAheadPageBytes; page > 0 {
		end = min(end, line/page*page+page)
	}

	return first, max(first, end)
}

// Lookup finds the way of set that holds the line of the process.
func (o Organization) Lookup(d *cache.DirectoryState, pid vm.PID, line uint64) (set, way int, found bool) {
	set = o.SetID(line)
	for way, block := range d.Sets[set].Blocks {
		if block.IsValid && block.Tag == line && vm.PID(block.PID) == pid {
			return set, way, true
		}
	}

	return set, -1, false
}

// Victim returns the way of set that the next line replaces: a free way if
// there is one, else the least recently used. A way whose line is still being
// read is not replaced; Victim returns -1 when every way is.
func Victim(d *cache.DirectoryState, set int) int {
	lru := -1
	for _, way := range d.Sets[set].LRUOrder {
		block := &d.Sets[set].Blocks[way]
		if block.IsLocked {
			continue
		}
		if !block.IsValid {
			return way
		}
		if lru < 0 {
			lru = way
		}
	}

	return lru
}

// Install puts the line of the process in the way of set, as the most
// recently used line of the set.
func Install(d *cache.DirectoryState, set, way int, pid vm.PID, line uint64) {
	block := &d.Sets[set].Blocks[way]
	block.Tag, block.PID, block.IsValid = line, uint32(pid), true
	cache.DirectoryVisit(d, set, way)
}
