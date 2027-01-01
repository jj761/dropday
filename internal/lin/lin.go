// Package lin checks whether the answers that buyers got could have come from a shop that serves one
// request at a time. Looking at the final stock cannot tell that: an answer may have been wrong at
// the moment it was given.
package lin

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"dropday/internal/history"

	"github.com/anishathalye/porcupine"
)

// Stored is an answer from the shop's idempotency records.
type Stored struct {
	Outcome string
	OrderID string
}

// Order is the final state of an order.
type Order struct {
	User   string
	Unit   int
	Status string
}

// Facts is what the database knows after the run. It settles requests that never got an answer.
type Facts struct {
	Answers map[string]Stored // by user and key, see AnswerID
	Orders  map[string]Order
}

// AnswerID names one reserve request, however often it was sent.
func AnswerID(user, key string) string { return user + "\n" + key }

// Stats says what became of the history.
type Stats struct {
	Requests   int `json:"requests"`   // reserves and cancels, as sent
	Operations int `json:"operations"` // that claim something and are therefore checked
	NoClaim    int `json:"no_claim"`   // "nothing free right now" promises nothing
	Resolved   int `json:"resolved"`   // had no answer, but the database shows that they happened
	NoEffect   int `json:"no_effect"`  // had no firm answer, and the database shows that they did not happen
}

type opID struct{ kind, id string }

// logical is one thing a buyer wanted. It may have been sent several times.
type logical struct {
	user           string
	invoke, answer int64
	outcome        string // "" until an answer that can be trusted
	order          string
}

// Operation is what the model looks at.
type operation struct {
	Outcome string
	User    int
	Name    string
	Unit    int
}

// Convert turns the recorded requests into operations with a known outcome.
//
// Repeats of one request count as one operation. It started with the first copy, and its effect
// happened before the first copy that was answered. Without any answer, the effect may have come at any
// later time, so the operation ends with the history.
func Convert(events []history.Event, facts Facts) ([]porcupine.Operation, Stats, error) {
	var (
		stats Stats
		end   int64
		byID  = map[opID]*logical{}
	)
	for _, e := range events {
		end = max(end, e.InvokeNS, e.ReturnNS)
		var id opID
		switch e.Op {
		case history.OpReserve:
			id = opID{e.Op, AnswerID(e.User, e.Key)}
		case history.OpCancel:
			id = opID{e.Op, e.OrderID}
		default:
			return nil, stats, fmt.Errorf("the history has a %s, but only reserve and cancel can be checked", e.Op)
		}
		stats.Requests++
		l := byID[id]
		if l == nil {
			l = &logical{user: e.User, invoke: e.InvokeNS, answer: math.MaxInt64}
			byID[id] = l
		}
		l.invoke = min(l.invoke, e.InvokeNS)
		if trusted(e) {
			if e.ReturnNS < l.answer {
				l.answer = e.ReturnNS
			}
			if l.outcome != "" && (l.outcome != e.Outcome || l.order != e.OrderID) {
				return nil, stats, fmt.Errorf("%s got two different answers to one request: %s and %s", e.User, l.outcome, e.Outcome)
			}
			l.outcome, l.order = e.Outcome, e.OrderID
		}
	}

	users := map[string]int{}
	var ops []porcupine.Operation
	for id, l := range byID {
		if l.outcome == "" {
			if !l.resolve(id, facts) {
				// Every copy was told "nothing free" by the hints, or none of them did anything.
				stats.NoEffect++
				continue
			}
			stats.Resolved++
			l.answer = end + 1
		}
		if l.outcome == history.Unavailable {
			stats.NoClaim++
			continue
		}
		if _, ok := users[l.user]; !ok {
			users[l.user] = len(users) + 1
		}
		op := operation{Outcome: l.outcome, User: users[l.user], Name: l.user}
		if l.order != "" {
			o, ok := facts.Orders[l.order]
			if !ok || o.Unit == 0 {
				return nil, stats, fmt.Errorf("%s was told about order %s, which has no unit", l.user, l.order)
			}
			op.Unit = o.Unit
		}
		ops = append(ops, porcupine.Operation{ClientId: op.User, Input: op, Call: l.invoke, Output: op.Outcome, Return: l.answer})
	}
	if len(users) > math.MaxUint16 {
		return nil, stats, errors.New("too many buyers for one check")
	}
	slices.SortFunc(ops, func(a, b porcupine.Operation) int {
		return cmp.Or(cmp.Compare(a.Call, b.Call), cmp.Compare(a.Return, b.Return))
	})
	stats.Operations = len(ops)
	return ops, stats, nil
}

// trusted reports whether an answer says for sure what the request did. "Nothing free" from the hints
// does not: an earlier copy of the same request may have got a unit without anybody hearing of it.
func trusted(e history.Event) bool {
	switch e.Outcome {
	case history.Reserved, history.AlreadyHave, history.SoldOut, history.Cancelled:
		return true
	case history.Unavailable:
		return e.Source == "db"
	}
	return false
}

// resolve finds out from the database what a request without an answer did. It returns false if that
// is nothing.
func (l *logical) resolve(id opID, facts Facts) bool {
	if id.kind == history.OpCancel {
		if facts.Orders[id.id].Status != "cancelled" {
			return false
		}
		l.outcome, l.order = history.Cancelled, id.id
		return true
	}
	a, ok := facts.Answers[id.id]
	l.outcome, l.order = a.Outcome, a.OrderID
	return ok
}

// model is the shop as a buyer may understand it: a shelf of units, each free or held by one user.
// The state holds two bytes per unit, the number of the user who has it or zero.
func model(units int) porcupine.Model {
	return porcupine.Model{
		Init: func() any { return string(make([]byte, 2*units)) },
		Step: func(state, input, _ any) (bool, any) {
			shelf, op := state.(string), input.(operation)
			switch op.Outcome {
			case history.Reserved:
				if op.Unit > units || holder(shelf, op.Unit) != 0 || holdsAny(shelf, op.User) {
					return false, state
				}
				return true, put(shelf, op.Unit, op.User)
			case history.AlreadyHave:
				return op.Unit <= units && holder(shelf, op.Unit) == op.User, state
			case history.Cancelled:
				if op.Unit > units || holder(shelf, op.Unit) != op.User {
					return false, state
				}
				return true, put(shelf, op.Unit, 0)
			case history.SoldOut:
				return !holdsAny(shelf, 0), state
			}
			return false, state
		},
		DescribeOperation: func(input, _ any) string {
			op := input.(operation)
			if op.Unit == 0 {
				return op.Name + ": " + op.Outcome
			}
			return fmt.Sprintf("%s: %s unit %d", op.Name, op.Outcome, op.Unit)
		},
		DescribeState: func(state any) string {
			held := 0
			for u := range units {
				if holder(state.(string), u+1) != 0 {
					held++
				}
			}
			return fmt.Sprintf("%d of %d units held", held, units)
		},
	}
}

func holder(shelf string, unit int) int {
	return int(shelf[2*unit-2])<<8 | int(shelf[2*unit-1])
}

// holdsAny reports whether the user has any unit. User 0 stands for nobody, so it finds a free unit.
func holdsAny(shelf string, user int) bool {
	for i := 0; i < len(shelf); i += 2 {
		if int(shelf[i])<<8|int(shelf[i+1]) == user {
			return true
		}
	}
	return false
}

func put(shelf string, unit, user int) string {
	b := []byte(shelf)
	binary.BigEndian.PutUint16(b[2*unit-2:], uint16(user)) // #nosec G115 -- Convert limits the number of users
	return string(b)
}

// Verdict is the result of a check.
type Verdict struct {
	Stats
	Linearizable bool    `json:"linearizable"`
	Finished     bool    `json:"finished"` // false if the search took too long, which proves nothing
	Seconds      float64 `json:"seconds"`
	Method       string  `json:"method"` // "parts" or "full search", see parts.go
	Why          string  `json:"why,omitempty"`
}

// Check searches for an order of the operations that explains every answer. If htmlFile is not empty,
// a picture is written there: of the unit or buyer that cannot be explained, or else of the busiest unit.
func Check(ops []porcupine.Operation, units int, limit time.Duration, htmlFile string) (Verdict, error) {
	started := time.Now()
	result, p, info := checkParts(ops, units, limit/2)
	m := p.model()
	v := Verdict{Method: "parts", Why: p.why}
	if result == porcupine.Unknown {
		m, v.Method = model(units), "full search"
		result, info = porcupine.CheckOperationsVerbose(m, ops, limit/2)
	}
	v.Linearizable, v.Finished, v.Seconds = result == porcupine.Ok, result != porcupine.Unknown, time.Since(started).Seconds()
	if htmlFile == "" {
		return v, nil
	}
	return v, porcupine.VisualizePath(m, info, htmlFile)
}
