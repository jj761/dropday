package lin

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"time"

	"dropday/internal/history"

	"github.com/anishathalye/porcupine"
)

// A search over the whole shop has to try every combination of what 200 units may have been doing. Most
// of that is not needed, because units hardly affect each other. So Check first looks at the parts:
//
//   - If the requests about one unit, or those of one buyer, have no order that explains them, then the
//     whole history has none either.
//   - The same is true if somebody was told "sold out", although at every moment between the request and the
//     answer one unit or another was free for certain.
//   - Otherwise the orders found for the units are merged into one order of everything, and that one is
//     replayed on the full model. If it explains every answer, it is the proof.
//
// Only if neither settles the matter does the full search run.

// part is what one unit or one buyer saw. Its operations must have an order of their own.
type part struct {
	ops  []porcupine.Operation
	unit bool
	why  string // what cannot be explained, if that is not plain from the picture
}

// split makes a part for each unit, with every "sold out", which claims that this unit was taken too, and
// a part for each buyer.
func split(ops []porcupine.Operation, units int) (byUnit, byUser []part) {
	perUnit, perUser := make([][]porcupine.Operation, units), map[int][]porcupine.Operation{}
	var soldOut []porcupine.Operation
	for _, o := range ops {
		op := o.Input.(operation)
		if op.Outcome == history.SoldOut {
			soldOut = append(soldOut, o)
			continue
		}
		if op.Unit >= 1 && op.Unit <= units {
			perUnit[op.Unit-1] = append(perUnit[op.Unit-1], o)
		}
		perUser[op.User] = append(perUser[op.User], o)
	}
	for _, own := range perUnit {
		byUnit = append(byUnit, part{ops: append(own, soldOut...), unit: true})
	}
	for _, own := range perUser {
		byUser = append(byUser, part{ops: own})
	}
	return byUnit, byUser
}

// span is a stretch of time in which a unit was free for certain, both ends included.
type span struct {
	from, to int64
	unit     int
}

// freeForCertain finds the times at which a unit cannot have been held by anybody: as many cancels were
// answered before as reserves had been sent until then. Nothing that was still on its way can change that.
func freeForCertain(ops []porcupine.Operation, units int) []span {
	type change struct {
		at int64
		by int
	}
	perUnit := make([][]change, units)
	for _, o := range ops {
		op := o.Input.(operation)
		if op.Unit < 1 || op.Unit > units {
			continue
		}
		switch op.Outcome {
		case history.Reserved:
			perUnit[op.Unit-1] = append(perUnit[op.Unit-1], change{o.Call, 1})
		case history.Cancelled:
			if o.Return < math.MaxInt64 {
				perUnit[op.Unit-1] = append(perUnit[op.Unit-1], change{o.Return + 1, -1})
			}
		}
	}
	var free []span
	for i, changes := range perUnit {
		slices.SortFunc(changes, func(a, b change) int { return cmp.Compare(a.at, b.at) })
		held, since := 0, int64(math.MinInt64)
		for j, c := range changes {
			if j > 0 && changes[j-1].at == c.at {
				held += c.by // at the same moment, so there is no time in between
				continue
			}
			if held <= 0 {
				free = append(free, span{since, c.at - 1, i + 1})
			}
			held, since = held+c.by, c.at
		}
		if held <= 0 {
			free = append(free, span{since, math.MaxInt64, i + 1})
		}
	}
	slices.SortFunc(free, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	return free
}

// falseSoldOut looks for a "sold out" that was wrong at every moment at which it may have been decided. Each
// unit by itself may well have been taken at some moment in between, so the units alone do not show it.
func falseSoldOut(ops []porcupine.Operation, units int) (part, bool) {
	free := freeForCertain(ops, units)
	for _, o := range ops {
		op := o.Input.(operation)
		if op.Outcome != history.SoldOut {
			continue
		}
		next, unit := o.Call, 0 // everything before next is covered
		for _, s := range free {
			if s.from > next || next > o.Return {
				break
			}
			if s.to >= next {
				if unit == 0 {
					unit = s.unit
				}
				if s.to >= o.Return {
					next = o.Return + 1
					break
				}
				next = s.to + 1
			}
		}
		if next <= o.Return {
			continue
		}
		p := part{unit: true, why: op.Name + " was told sold_out, but at every moment between the request and the answer a unit was free, at first unit " + strconv.Itoa(unit)}
		for _, other := range ops {
			if other.Input.(operation).Unit == unit {
				p.ops = append(p.ops, other)
			}
		}
		p.ops = append(p.ops, o)
		return p, true
	}
	return part{}, false
}

// renumber gives the buyers of a part the numbers 0, 1, 2 and so on, since the picture has a row for each number.
func (p part) renumber() {
	rows := map[int]int{}
	for i, o := range p.ops {
		if _, ok := rows[o.ClientId]; !ok {
			rows[o.ClientId] = len(rows)
		}
		p.ops[i].ClientId = rows[o.ClientId]
	}
}

// model of one unit: the buyer who holds it, or 0. Model of one buyer: the unit they hold, or 0.
func (p part) model() porcupine.Model {
	full := model(0)
	return porcupine.Model{
		Init: func() any { return 0 },
		Step: func(state, input, _ any) (bool, any) {
			held, op := state.(int), input.(operation)
			own := op.Unit
			if p.unit {
				own = op.User
			}
			switch op.Outcome {
			case history.Reserved:
				return held == 0, own
			case history.AlreadyHave:
				return held == own, held
			case history.Cancelled:
				return held == own, 0
			case history.SoldOut:
				return held != 0, held
			}
			return false, held
		},
		DescribeOperation: full.DescribeOperation,
		DescribeState: func(state any) string {
			if state.(int) == 0 {
				return "free"
			}
			return "held"
		},
	}
}

// point is an operation with the moment at which it is supposed to have happened.
type point struct {
	at  int64
	seq int // position among the operations of its unit
	op  porcupine.Operation
}

// merge lets every operation happen as early as the order of its unit allows. It returns nil if a "sold out"
// does not fit anywhere, which does not mean that no other order would do.
func merge(orders [][]porcupine.Operation, ops []porcupine.Operation, units int) []point {
	var points []point
	for _, order := range orders {
		last := int64(0)
		for i, o := range order {
			if o.Input.(operation).Outcome == history.SoldOut {
				continue
			}
			last = max(last, o.Call)
			points = append(points, point{last, i, o})
		}
	}
	byTime := func(a, b point) int { return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.seq, b.seq)) }
	slices.SortStableFunc(points, byTime)

	// The times from which on every unit was taken, and until when.
	var full []span
	held := 0
	for _, p := range points {
		switch p.op.Input.(operation).Outcome {
		case history.Reserved:
			if held++; held == units {
				full = append(full, span{from: p.at, to: math.MaxInt64})
			}
		case history.Cancelled:
			if held == units {
				full[len(full)-1].to = p.at
			}
			held--
		}
	}
	for _, o := range ops {
		if o.Input.(operation).Outcome != history.SoldOut {
			continue
		}
		i := slices.IndexFunc(full, func(s span) bool { return max(s.from, o.Call) < min(s.to, o.Return) })
		if i < 0 {
			return nil
		}
		// After the reservation that took the last unit, which may have the same time.
		points = append(points, point{max(full[i].from, o.Call), 1 << 30, o})
	}
	slices.SortStableFunc(points, byTime)
	return points
}

// explains replays the points on the full model. True is a proof: every operation happened between its
// request and its answer, and every answer was right at that moment.
func explains(points []point, ops []porcupine.Operation, units int) bool {
	if len(points) != len(ops) {
		return false
	}
	m := model(units)
	state := m.Init()
	last := int64(0)
	for _, p := range points {
		if p.at < last || p.at < p.op.Call || p.at > p.op.Return {
			return false
		}
		last = p.at
		ok, next := m.Step(state, p.op.Input, p.op.Output)
		if !ok {
			return false
		}
		state = next
	}
	return true
}

// checkParts returns Ok or Illegal if the parts settle the question, and Unknown if they do not. The part
// that it returns is the one that cannot be explained, or else the busiest unit, as an example.
func checkParts(ops []porcupine.Operation, units int, limit time.Duration) (porcupine.CheckResult, part, porcupine.LinearizationInfo) {
	deadline := time.Now().Add(limit)
	if p, found := falseSoldOut(ops, units); found {
		p.renumber()
		_, info := porcupine.CheckOperationsVerbose(p.model(), p.ops, limit)
		return porcupine.Illegal, p, info
	}
	byUnit, byUser := split(ops, units)
	var (
		orders    [][]porcupine.Operation
		shown     part
		shownInfo porcupine.LinearizationInfo
		allFound  = true
	)
	for _, p := range slices.Concat(byUnit, byUser) {
		p.renumber()
		result, info := porcupine.CheckOperationsVerbose(p.model(), p.ops, max(time.Until(deadline), time.Millisecond))
		switch result {
		case porcupine.Illegal:
			return porcupine.Illegal, p, info
		case porcupine.Unknown:
			allFound = false
			continue
		}
		if p.unit {
			if len(p.ops) > 0 {
				orders = append(orders, longest(info))
			}
			if len(p.ops) > len(shown.ops) {
				shown, shownInfo = p, info
			}
		}
	}
	if allFound && explains(merge(orders, ops, units), ops, units) {
		return porcupine.Ok, shown, shownInfo
	}
	return porcupine.Unknown, shown, shownInfo
}

func longest(info porcupine.LinearizationInfo) []porcupine.Operation {
	var best []porcupine.Operation
	for _, partition := range info.PartialLinearizationsOperations() {
		for _, order := range partition {
			if len(order) > len(best) {
				best = order
			}
		}
	}
	return best
}
