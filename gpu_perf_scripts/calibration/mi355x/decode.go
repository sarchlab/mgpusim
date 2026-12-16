// Command decode probes the current CDNA3 decoder at known gfx950 instruction
// boundaries. Input is one hex-encoded instruction per line, in byte order.
package main

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func probe(decoder *insts.Disassembler, code []byte) (result string) {
	// Unsupported encodings can panic. Keep the next probe independent.
	defer func() {
		if recover() != nil {
			result = "decoder_panic"
		}
	}()

	inst, err := decoder.Decode(code)
	if err != nil {
		return "decode_error"
	}
	if inst.ByteSize != len(code) {
		return "length_mismatch"
	}

	// Match the disassembler's FLAT spelling for a GLOBAL segment.
	if inst.Segment == 2 {
		return strings.Replace(inst.InstName, "flat_", "global_", 1)
	}

	return inst.InstName
}

func main() {
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true

	in := bufio.NewScanner(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	for in.Scan() {
		code, err := hex.DecodeString(in.Text())
		if err != nil || len(code) < 4 || len(code)%4 != 0 {
			log.Fatal("invalid instruction bytes")
		}
		fmt.Fprintln(out, probe(decoder, code))
	}
	if err := in.Err(); err != nil {
		log.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		log.Fatal(err)
	}
}
