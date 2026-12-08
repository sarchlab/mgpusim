package vectorbatch

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func TestReadSelectionWireTypes(t *testing.T) {
	line := messaging.Msg{ID: 1, Src: "CU.Vector", Dst: "ROB.Top", TrafficBytes: 4,
		Payload: memprotocol.ReadReq{Address: 128, AccessByteSize: 128}}
	env := WithReadWords(Request(2, []messaging.Msg{line}), [][]uint64{{0, 8}})
	wire, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var restored messaging.Msg
	if err := json.Unmarshal(wire, &restored); err != nil || !reflect.DeepEqual(env, restored) {
		t.Fatalf("masked read round trip: %v, %+v", err, restored)
	}
	wrong := bytes.Replace(wire, []byte("memprotocol.ReadReq"), []byte("memprotocol.WriteReq"), 1)
	if err := json.Unmarshal(wrong, &restored); err == nil {
		t.Fatal("accepted a write member in a vector read")
	}
}

func TestStoreSectorWireTypes(t *testing.T) {
	line := messaging.Msg{ID: 1, Src: "CU.Vector", Dst: "ROB.Top", TrafficBytes: 4,
		Payload: memprotocol.WriteReq{Address: 128, Data: []byte{1, 2, 0, 0}, DirtyMask: []bool{true, true, false, false}}}
	sectors := [][]vectorcacheprotocol.StoreSector{{{ID: 3, Members: 2}}}
	env := WithStoreSectors(Request(2, []messaging.Msg{line}), sectors, 0)
	wire, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var restored messaging.Msg
	if err := json.Unmarshal(wire, &restored); err != nil || !reflect.DeepEqual(env, restored) {
		t.Fatalf("store sector round trip: %v, %+v", err, restored)
	}
	wrong := bytes.Replace(wire, []byte("memprotocol.WriteReq"), []byte("memprotocol.ReadReq"), 1)
	if err := json.Unmarshal(wrong, &restored); err == nil {
		t.Fatal("accepted a read member in a sector write")
	}
}

// A store keeps its sectors and its non-temporal hint in either order of marking.
func TestNonTemporalStoreKeepsItsSectors(t *testing.T) {
	line := messaging.Msg{ID: 1, Src: "CU.Vector", Dst: "ROB.Top", TrafficBytes: 4,
		Payload: memprotocol.WriteReq{Address: 128, Data: []byte{1}, DirtyMask: []bool{true}}}
	sectors := [][]vectorcacheprotocol.StoreSector{{{ID: 3, Members: 1}}}
	if IsNonTemporal(WithStoreSectors(Request(2, []messaging.Msg{line}), sectors, 7)) {
		t.Fatal("a temporal store became non-temporal")
	}
	for _, env := range []messaging.Msg{
		WithNonTemporal(WithStoreSectors(Request(2, []messaging.Msg{line}), sectors, 7)),
		WithStoreSectors(WithNonTemporal(Request(2, []messaging.Msg{line})), sectors, 7),
	} {
		p, ok := env.Payload.(SectorWriteReq)
		if !ok || !p.NonTemporal || !IsNonTemporal(env) || p.PayloadID != 7 || !reflect.DeepEqual(p.Sectors, sectors) ||
			len(Requests(env)) != 1 {
			t.Fatalf("NT sector store %+v", env.Payload)
		}
	}
}
