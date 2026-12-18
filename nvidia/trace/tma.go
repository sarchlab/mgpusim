package trace

import (
	"slices"
	"strconv"
	"strings"
)

// Address modes of a TMA trace line. They continue the numbering of the
// regular address compression modes 0-2.
const (
	tmaListAll   = 3 // transfer count, then every address
	tmaBaseDelta = 4 // base address, transfer count, then the deltas
)

// TMATransfer is the copy that one TMA instruction (UTMALDG, UBLKCP, ...)
// starts. The simulator does not model the copy yet: the instruction takes one
// cycle and sends no memory request.
type TMATransfer struct {
	ElementBytes  int    // bytes per element
	MbarAddress   uint64 // shared-memory address of the mbarrier, 0 if none
	IsMulticast   bool
	MulticastMask uint64 // thread blocks of the cluster that receive the data
	ByteCount     int64
	OOBByteCount  int64 // bytes outside the tensor, which are not read
	ElementCount  int   // elements, including the ones outside the tensor
	// Ranges is the global memory that the copy touches, in trace order, with
	// consecutive elements merged. It is empty if the trace has no address:
	// the tracer writes base address 0 for a copy of one element.
	Ranges []AddressRange
}

// AddressRange is Bytes bytes of memory from Start.
type AddressRange struct {
	Start uint64
	Bytes uint64
}

var tmaOpcodes = []string{
	"UTMALDG", "UTMASTG", "UTMAPF", "UTMAREDG", "UBLKCP", "UBLKPF", "UBLKRED",
}

// IsTMAOpcode reports whether a SASS opcode is a tensor memory accelerator
// copy, whose trace line has its own memory fields.
func IsTMAOpcode(op string) bool {
	return slices.ContainsFunc(tmaOpcodes, func(p string) bool {
		return strings.HasPrefix(op, p)
	})
}

// hasCommitGroupFlag reports whether the trace line of an opcode has the
// is_gmma_commit_group field before mem_width.
func hasCommitGroupFlag(op string) bool {
	return strings.Contains(op, "GMMA")
}

// parseTMATransfer parses the fields after the registers of a TMA line:
//
//	width mbar_address is_multicast [multicast_mask] byte_count oob_byte_count
//	address_mode ... immediate immediate2 [NoVal | Val ...]
//
// The immediates are not kept, the tracer does not set them for TMA. Elements
// outside the tensor have no address, so a line can have fewer addresses than
// its transfer count says.
func parseTMATransfer(elems []string) *TMATransfer {
	t := &TMATransfer{
		ElementBytes: mustAtoi(elems[0]),
		MbarAddress:  mustParseHex(elems[1]),
		IsMulticast:  mustAtoi(elems[2]) != 0,
	}
	elems = elems[3:]

	if t.IsMulticast {
		t.MulticastMask = mustParseHex(elems[0])
		elems = elems[1:]
	}

	t.ByteCount = int64(mustAtoi(elems[0]))
	t.OOBByteCount = int64(mustAtoi(elems[1]))
	mode := mustAtoi(elems[2])
	elems = elems[3:]

	switch mode {
	case tmaListAll:
		t.ElementCount = mustAtoi(elems[0])
		for _, a := range tmaAddressFields(elems[1:], t.ElementCount) {
			t.addElement(mustParseHex(a))
		}
	case tmaBaseDelta:
		addr := mustParseHex(elems[0])
		t.ElementCount = mustAtoi(elems[1])

		if addr == 0 || t.ElementCount == 0 {
			break
		}

		t.addElement(addr)
		for _, d := range tmaAddressFields(elems[2:], t.ElementCount-1) {
			addr += uint64(int64(mustAtoi(d)))
			t.addElement(addr)
		}
	default:
		panic("unknown TMA address mode " + strconv.Itoa(mode))
	}

	return t
}

// tmaAddressFields returns the address fields at the start of elems: at most
// limit, and not the two immediates that end the line or precede NoVal or Val.
func tmaAddressFields(elems []string, limit int) []string {
	end := slices.IndexFunc(elems, func(e string) bool {
		return e == "NoVal" || e == "Val"
	})
	if end < 0 {
		end = len(elems)
	}

	return elems[:max(min(end-2, limit), 0)]
}

func (t *TMATransfer) addElement(addr uint64) {
	size := uint64(t.ElementBytes)

	if n := len(t.Ranges); n > 0 {
		last := &t.Ranges[n-1]
		if last.Start+last.Bytes == addr {
			last.Bytes += size
			return
		}
	}

	t.Ranges = append(t.Ranges, AddressRange{Start: addr, Bytes: size})
}
