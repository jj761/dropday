package lin

import (
	"math/rand/v2"
	"testing"
	"time"

	"dropday/internal/history"

	"github.com/anishathalye/porcupine"
)

// randomOps plays buyers against a correct shop. Each operation happens at one moment, and its request and
// answer lie somewhere around it. A lie changes one operation into something that may not be explainable.
func randomOps(rng *rand.Rand, units, buyers, steps int, spread int64, lie bool) []porcupine.Operation {
	owner, holds, busyUntil := make([]int, units+1), make([]int, buyers+1), make([]int64, buyers+1)
	var ops []porcupine.Operation
	for i := range steps {
		at := int64(i+1) * 10
		user := 1 + rng.IntN(buyers)
		if busyUntil[user] >= at {
			continue
		}
		op := operation{User: user, Name: "buyer"}
		free := 0
		for u := 1; u <= units; u++ {
			if owner[u] == 0 && (free == 0 || rng.IntN(2) == 0) {
				free = u
			}
		}
		switch {
		case holds[user] != 0 && rng.IntN(3) == 0:
			op.Outcome, op.Unit = history.AlreadyHave, holds[user]
		case holds[user] != 0:
			op.Outcome, op.Unit = history.Cancelled, holds[user]
			owner[op.Unit], holds[user] = 0, 0
		case free != 0:
			op.Outcome, op.Unit = history.Reserved, free
			owner[free], holds[user] = user, free
		default:
			op.Outcome = history.SoldOut
		}
		call, answer := max(at-rng.Int64N(spread), busyUntil[user]+1), at+rng.Int64N(spread)
		busyUntil[user] = answer
		if rng.IntN(10) == 0 {
			answer = int64(steps+1)*10 + spread // never answered
		}
		ops = append(ops, porcupine.Operation{ClientId: user, Input: op, Call: call, Output: op.Outcome, Return: answer})
	}
	if lie && len(ops) > 0 {
		i := rng.IntN(len(ops))
		op := ops[i].Input.(operation)
		switch rng.IntN(3) {
		case 0:
			op.Outcome, op.Unit = history.SoldOut, 0
		case 1:
			op.Outcome, op.Unit = history.Reserved, 1+rng.IntN(units)
		default:
			ops = append(ops[:i], ops[i+1:]...)
			return ops
		}
		ops[i].Input, ops[i].Output = op, op.Outcome
	}
	return ops
}

func TestPartsAgreeWithTheFullSearch(t *testing.T) {
	const units = 3
	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a failing history must be repeatable
	seen := map[porcupine.CheckResult]map[porcupine.CheckResult]int{}
	for i := range 4000 {
		ops := randomOps(rng, units, 5, 14, 40, i%2 == 1)
		want := porcupine.CheckOperationsTimeout(model(units), ops, 0)
		got, _, _ := checkParts(ops, units, time.Second)
		if seen[want] == nil {
			seen[want] = map[porcupine.CheckResult]int{}
		}
		seen[want][got]++
		if got != porcupine.Unknown && got != want {
			t.Fatalf("history %d: the parts say %s, the full search says %s: %+v", i, got, want, ops)
		}
	}
	t.Logf("full search -> parts: %v", seen)
	for _, r := range []porcupine.CheckResult{porcupine.Ok, porcupine.Illegal} {
		if seen[r][r] < 500 {
			t.Errorf("only %d histories were found to be %s by the parts: %v", seen[r][r], r, seen)
		}
	}
}

// Each unit was taken at some moment while the buyer waited, but never both at once.
func TestUnitsTakenInTurnAreNotSoldOut(t *testing.T) {
	op := func(outcome string, user, unit int, call, answer int64) porcupine.Operation {
		return porcupine.Operation{ClientId: user, Input: operation{Outcome: outcome, User: user, Name: "buyer", Unit: unit}, Call: call, Output: outcome, Return: answer}
	}
	ops := func(secondReserve int64) []porcupine.Operation {
		return []porcupine.Operation{
			op(history.Reserved, 1, 1, 0, 10), op(history.Cancelled, 1, 1, 80, 100),
			op(history.Reserved, 2, 2, secondReserve, 210), op(history.SoldOut, 3, 0, 50, 250),
		}
	}
	for call, want := range map[int64]bool{101: false, 100: true, 90: true} {
		v, err := Check(ops(call), 2, time.Second, "")
		if err != nil || !v.Finished || v.Linearizable != want || (!want && v.Method != "parts") || (v.Why == "") != want {
			t.Errorf("second reserve sent at %d: %+v, %v", call, v, err)
		}
		if full := porcupine.CheckOperations(model(2), ops(call)); full != want {
			t.Errorf("second reserve sent at %d: the full search says %v", call, full)
		}
	}
}

// The size of the real experiment. There are fewer buyers than units, so nobody is told "sold out", as in the
// experiment, where units are held but never paid for.
func TestLargeHistoryIsQuick(t *testing.T) {
	const units = 200
	rng := rand.New(rand.NewPCG(3, 4)) // #nosec G404 -- only a test
	for name, want := range map[string]bool{"correct": true, "false answer": false} {
		ops := randomOps(rng, units, 150, 3000, 300, false)
		if !want {
			op := operation{Outcome: history.SoldOut, User: 151, Name: "buyer"}
			ops = append(ops, porcupine.Operation{ClientId: 151, Input: op, Call: 15_000, Output: op.Outcome, Return: 15_100})
		}
		v, err := Check(ops, units, 20*time.Second, "")
		if err != nil || !v.Finished || v.Linearizable != want || v.Method != "parts" {
			t.Errorf("%s, %d operations: %+v, %v", name, len(ops), v, err)
		}
	}
}
