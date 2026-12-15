package stridedaccess

import "embed"

//go:embed *.hsaco
var objects embed.FS

func (b *Benchmark) codeObject() []byte {
	name := "strided_access"
	if b.Sweep == "page" {
		name += "_page"
	} else if b.LoadMode == "buffer" {
		name += "_buffer"
	}
	if b.NonTemporal {
		name += "_nt"
	}
	data, err := objects.ReadFile(name + ".hsaco")
	if err != nil {
		panic(err)
	}
	return data
}
