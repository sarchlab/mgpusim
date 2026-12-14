// Package tier5 runs the gfx942 inference plans from GPU Benchmarks.
// Only weights and prompts come from files. All intermediate tensors,
// including the KV cache and generated tokens, live on the simulated GPU.
package tier5

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

//go:embed cases.jsonl.gz
var manifest []byte

type Parameters struct {
	Benchmark string `json:"benchmark"`
	ModelSize int    `json:"model_size"`
	Precision string `json:"precision"`
	Batch     int    `json:"batch"`
	Context   int    `json:"context"`
}

type caseSpec struct {
	Parameters
	ID        int `json:"id"`
	Generated int `json:"generated"`
	Vocab     int `json:"vocab"`
}

type buffer struct {
	Name   string `json:"name"`
	Bytes  int    `json:"bytes"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Zero   bool   `json:"zero"`
}

type launch struct {
	librarykernel.Launch
	Op   string `json:"op"`
	Step int    `json:"step"`
}

type plan struct {
	caseSpec
	Buffers  []buffer `json:"buffers"`
	Launches []launch `json:"launches"`
}

func (p Parameters) lookup() (caseSpec, error) {
	r, err := gzip.NewReader(bytes.NewReader(manifest))
	if err != nil {
		return caseSpec{}, err
	}
	defer r.Close()
	d := json.NewDecoder(r)
	for {
		var c caseSpec
		if err := d.Decode(&c); err == io.EOF {
			return caseSpec{}, fmt.Errorf("no inference case for %+v", p)
		} else if err != nil {
			return caseSpec{}, err
		}
		if c.Parameters == p {
			return c, nil
		}
	}
}

// The release reference pins these files independently of the archive.
// Unpinned local bundles can also be exercised before a hardware sweep.
func readJSON(dir string, id int, digest string, dst any) error {
	path := filepath.Join(dir, strconv.Itoa(id)+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if digest != "" && fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
		return fmt.Errorf("wrong SHA256 for %s", path)
	}
	return json.Unmarshal(raw, dst)
}

func (b *Benchmark) readPlan() (*plan, error) {
	c, err := b.Parameters.lookup()
	if err != nil {
		return nil, err
	}
	if b.Bundle == "" || b.TokenLimit < 0 || b.TokenLimit > c.Generated {
		return nil, fmt.Errorf("case %d requires a bundle and a token limit in [0,%d]", c.ID, c.Generated)
	}
	p := &plan{}
	p.ID = -1
	if err := readJSON(filepath.Join(b.Bundle, "plans"), c.ID, b.PlanSHA256, p); err != nil {
		return nil, err
	}
	if p.caseSpec != c {
		return nil, fmt.Errorf("inference plan differs from case %d", c.ID)
	}
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("inference case %d: %w", c.ID, err)
	}
	return p, nil
}

func (p *plan) validate() error {
	sizes := make(map[string]int)
	for _, buf := range p.Buffers {
		if buf.Name == "" || sizes[buf.Name] != 0 || buf.Bytes <= 0 {
			return fmt.Errorf("empty or duplicate buffer %q", buf.Name)
		}
		input := buf.Name == "weights" || buf.Name == "prompt"
		if input != (buf.File != "") || input && (buf.Zero || !filepath.IsLocal(buf.File) || buf.SHA256 == "") {
			return fmt.Errorf("invalid initialization for %s", buf.Name)
		}
		sizes[buf.Name] = buf.Bytes
	}
	n := p.Generated * p.Batch
	if sizes["tokens"] != 4*n || sizes["logits"] != 2*n*p.Vocab || sizes["prompt"] != 4*p.Batch*p.Context ||
		sizes["weights"] == 0 || sizes["kv"] == 0 {
		return fmt.Errorf("missing or incorrectly sized inference buffers")
	}
	return p.validateLaunches(sizes)
}

// An argmax terminates each step. The following step consumes its tokens
// through the same allocation without a host round trip.
func (p *plan) validateLaunches(sizes map[string]int) error {
	step := 0
	used := map[string]bool{}
	for i, l := range p.Launches {
		if l.Step != step || step >= p.Generated || l.Op == "" {
			return fmt.Errorf("unexpected step or operation at dispatch %d", i)
		}
		if err := l.Validate(); err != nil {
			return fmt.Errorf("dispatch %d: %w", i, err)
		}
		for _, ptr := range l.Pointers {
			if ptr.Addend >= uint64(sizes[ptr.Buffer]) {
				return fmt.Errorf("dispatch %d: pointer outside %s", i, ptr.Buffer)
			}
		}
		if len(used) == 0 && !p.startsStep(l) {
			return fmt.Errorf("missing prompt or previous tokens at step %d", step)
		}
		if l.Op == "argmax" {
			if !used["kv"] || !used["weights"] || !used["logits"] ||
				!l.references("tokens", 4*step*p.Batch) || !l.references("logits", 2*step*p.Batch*p.Vocab) {
				return fmt.Errorf("missing inference dependency at step %d", step)
			}
			clear(used)
			step++
			continue
		}
		for _, ptr := range l.Pointers {
			used[ptr.Buffer] = true
		}
	}
	if step != p.Generated {
		return fmt.Errorf("got %d argmax steps, want %d", step, p.Generated)
	}
	return nil
}

func (p *plan) startsStep(l launch) bool {
	if l.Op != "embed" {
		return false
	}
	if l.Step == 0 {
		return l.references("prompt", 0)
	}
	return l.references("tokens", 4*(l.Step-1)*p.Batch)
}

func (l launch) references(name string, offset int) bool {
	for _, ptr := range l.Pointers {
		if ptr.Buffer == name && ptr.Addend == uint64(offset) {
			return true
		}
	}
	return false
}
