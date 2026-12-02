package vectorbatch

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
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
