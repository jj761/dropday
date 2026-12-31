package lin

import (
	"testing"
	"time"

	"dropday/internal/history"
)

// The orders of all tests: o1 and o2 are for unit 1, o3 is for unit 2.
var facts = Facts{
	Orders: map[string]Order{
		"o1": {"anna", 1, "cancelled"}, "o2": {"ben", 1, "reserved"}, "o3": {"cleo", 2, "reserved"}, "o4": {"dan", 1, "reserved"},
	},
	Answers: map[string]Stored{AnswerID("ben", "lost"): {history.Reserved, "o2"}},
}

func reserve(user, key, outcome, order string, from, to int64) history.Event {
	return history.Event{User: user, Op: history.OpReserve, Key: key, Outcome: outcome, OrderID: order, InvokeNS: from, ReturnNS: to, Source: "db"}
}

func cancel(user, order, outcome string, from, to int64) history.Event {
	return history.Event{User: user, Op: history.OpCancel, OrderID: order, Outcome: outcome, InvokeNS: from, ReturnNS: to}
}

func TestHistories(t *testing.T) {
	const units = 2
	hint := reserve("eve", "h", history.Unavailable, "", 3, 4)
	hint.Source = "hint"
	for name, c := range map[string]struct {
		events []history.Event
		want   bool
	}{
		"reserve, cancel, reserve again": {[]history.Event{
			reserve("anna", "a", history.Reserved, "o1", 1, 2), reserve("anna", "a2", history.AlreadyHave, "o1", 3, 4),
			cancel("anna", "o1", history.Cancelled, 5, 6), reserve("ben", "b", history.Reserved, "o2", 7, 8),
		}, true},
		"cancel and reserve at the same time": {[]history.Event{
			reserve("anna", "a", history.Reserved, "o1", 1, 2), cancel("anna", "o1", history.Cancelled, 3, 9), reserve("ben", "b", history.Reserved, "o2", 4, 5),
		}, true},
		"one unit sold twice": {[]history.Event{
			reserve("dan", "d", history.Reserved, "o4", 1, 2), reserve("ben", "b", history.Reserved, "o2", 1, 3),
		}, false},
		"unit given away before it was returned": {[]history.Event{
			reserve("anna", "a", history.Reserved, "o1", 1, 2), reserve("ben", "b", history.Reserved, "o2", 3, 4), cancel("anna", "o1", history.Cancelled, 5, 6),
		}, false},
		"sold out while everything is held": {[]history.Event{
			reserve("ben", "b", history.Reserved, "o2", 1, 2), reserve("cleo", "c", history.Reserved, "o3", 1, 2), reserve("eve", "e", history.SoldOut, "", 3, 4),
		}, true},
		"sold out while a unit is free": {[]history.Event{
			reserve("ben", "b", history.Reserved, "o2", 1, 2), reserve("eve", "e", history.SoldOut, "", 3, 4), reserve("cleo", "c", history.Reserved, "o3", 5, 6),
		}, false},
		"nothing free right now is never wrong": {[]history.Event{
			reserve("eve", "e", history.Unavailable, "", 1, 2), hint,
		}, true},
		"a lost cancel is found in the database": {[]history.Event{
			reserve("anna", "a", history.Reserved, "o1", 1, 2), cancel("anna", "o1", history.Unknown, 3, 4), reserve("ben", "b", history.Reserved, "o2", 5, 6),
		}, true},
		"a cancel that never happened frees nothing": {[]history.Event{
			reserve("dan", "d", history.Reserved, "o4", 1, 2), cancel("dan", "o4", history.Unknown, 3, 4), reserve("ben", "b", history.Reserved, "o2", 5, 6),
		}, false},
		"a lost reserve still took the unit": {[]history.Event{
			reserve("ben", "lost", history.Unknown, "", 1, 2), reserve("dan", "d", history.Reserved, "o4", 3, 4), cancel("dan", "o4", history.Cancelled, 5, 6),
		}, true}, // it may have happened after the cancel
		"a hint does not hide what an earlier copy did": {[]history.Event{
			reserve("ben", "lost", history.Unknown, "", 1, 2), {User: "ben", Op: history.OpReserve, Key: "lost", Outcome: history.Unavailable, Source: "hint", InvokeNS: 3, ReturnNS: 4},
			reserve("ben", "b2", history.AlreadyHave, "o2", 5, 6),
		}, true},
		"copies count once": {[]history.Event{
			reserve("ben", "b", history.Reserved, "o2", 1, 9), reserve("ben", "b", history.Reserved, "o2", 2, 3), reserve("ben", "b2", history.AlreadyHave, "o2", 4, 5),
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			ops, stats, err := Convert(c.events, facts)
			if err != nil {
				t.Fatal(err)
			}
			v, err := Check(ops, units, time.Second, "")
			if err != nil || !v.Finished || v.Linearizable != c.want {
				t.Errorf("verdict %+v, stats %+v, err %v; want linearizable = %v", v, stats, err, c.want)
			}
		})
	}
}

func TestConvertRejects(t *testing.T) {
	for name, events := range map[string][]history.Event{
		"different answers": {reserve("ben", "b", history.Reserved, "o2", 1, 2), reserve("ben", "b", history.AlreadyHave, "o2", 3, 4)},
		"payments":          {{User: "ben", Op: history.OpCheckout, OrderID: "o2"}},
		"unknown order":     {reserve("ben", "b", history.Reserved, "o9", 1, 2)},
	} {
		if _, _, err := Convert(events, facts); err == nil {
			t.Errorf("%s were accepted", name)
		}
	}
}
