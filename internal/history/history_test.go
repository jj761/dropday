package history

import (
	"encoding/json"
	"testing"
)

func TestAppendJSONMatchesTheStandardEncoder(t *testing.T) {
	for _, e := range []Event{
		{},
		{User: "u1", Op: OpReserve, Key: "k-1", InvokeNS: 1, ReturnNS: 2, Code: 201, Outcome: Reserved,
			OrderID: "0199", UnitID: 7, Source: "db", Replayed: true},
		{User: "u2", Op: OpCancel, InvokeNS: 5, ReturnNS: 6, Outcome: Unknown},
	} {
		want, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(e.AppendJSON(nil)); got != string(want)+"\n" {
			t.Errorf("got  %swant %s", got, want)
		}
	}
}
