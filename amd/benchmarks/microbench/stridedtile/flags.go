package stridedtile

import "flag"

// Register binds tile controls without changing the legacy layouts.
func (l *Layout) Register(fs *flag.FlagSet) {
	fs.IntVar(&l.TileWidth, "tile-width", 0, "Lanes per tile row (2, 4, 8, 16).")
	fs.IntVar(&l.RowStrideBytes, "row-stride-bytes", 0, "Tile row pitch in bytes.")
	fs.StringVar(&l.LaneOrder, "lane-order", "", "Tile lane permutation (linear or interleave).")
}

// SetDefaults applies native defaults only when tile mode was selected.
func (l *Layout) SetDefaults(fs *flag.FlagSet, sweep string) {
	if sweep != "tile" {
		return
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if !explicit["tile-width"] {
		l.TileWidth = 8
	}
	if !explicit["row-stride-bytes"] {
		l.RowStrideBytes = 448
	}
	if !explicit["lane-order"] {
		l.LaneOrder = "linear"
	}
}
