package swarm

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"dropday/internal/history"
)

// Habits describes how buyers behave. Tests make them much faster.
type Habits struct {
	DoubleClick float64 // chance of sending the same reserve twice at once
	Abandon     float64 // chance of reserving and then doing nothing
	Cancel      float64 // chance of reserving and then cancelling

	Patience             time.Duration // how long to keep trying for a unit
	MaxWait              time.Duration // longest pause between two attempts
	PollMin, PollMax     time.Duration // waiting for the sale to open
	ResendMin, ResendMax time.Duration // after "busy" or no answer at all
	MaxResends           int
	ThinkMin, ThinkMax   time.Duration // holding a unit before deciding
}

// DefaultHabits is the crowd used in the experiments.
var DefaultHabits = Habits{
	DoubleClick: 0.03, Abandon: 0.12, Cancel: 0.04,
	Patience: 120 * time.Second, MaxWait: 8 * time.Second,
	PollMin: time.Second, PollMax: 2 * time.Second,
	ResendMin: 500 * time.Millisecond, ResendMax: 2 * time.Second, MaxResends: 6,
	ThinkMin: 3 * time.Second, ThinkMax: 60 * time.Second,
}

type buyer struct {
	id        string
	token     string
	keyPrefix string
	keys      int
	rng       *rand.Rand
	habits    *Habits
	client    *client
	saleID    string
	opensAt   time.Time
}

func (b *buyer) newKey() string {
	b.keys++
	return fmt.Sprintf("%s-%d", b.keyPrefix, b.keys)
}

func (b *buyer) between(from, to time.Duration) time.Duration {
	if to <= from {
		return from
	}
	return from + time.Duration(b.rng.Int64N(int64(to-from)))
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// run is one buyer's visit, from arriving to leaving.
func (b *buyer) run(ctx context.Context) {
	if !b.waitForOpening(ctx) {
		return
	}
	held, ok := b.getUnit(ctx)
	if !ok || !sleep(ctx, b.between(b.habits.ThinkMin, b.habits.ThinkMax)) {
		return
	}
	// Until checkout exists, everybody who does not cancel lets the hold run out.
	if roll := b.rng.Float64(); roll >= b.habits.Abandon && roll < b.habits.Abandon+b.habits.Cancel {
		b.cancel(ctx, held.OrderID)
	}
}

func (b *buyer) waitForOpening(ctx context.Context) bool {
	for time.Now().Before(b.opensAt) {
		if info, err := b.client.sale(ctx, b.saleID); err == nil && info.Status != "upcoming" {
			break
		}
		if !sleep(ctx, b.between(b.habits.PollMin, b.habits.PollMax)) {
			return false
		}
	}
	return true
}

// getUnit keeps trying until the buyer has a unit, is told it is over, or runs out of patience.
func (b *buyer) getUnit(ctx context.Context) (answer, bool) {
	deadline := time.Now().Add(b.habits.Patience)
	for attempt := 0; ; attempt++ {
		a := b.reserve(ctx)
		switch a.Outcome {
		case history.Reserved, history.AlreadyHave:
			return a, true
		case history.Unavailable, history.TooEarly:
			// Try again below, as a new attempt.
		default:
			return a, false
		}
		// People check less and less often, so the pause doubles each time.
		wait := min(a.retryAfter<<min(attempt, 6), b.habits.MaxWait)
		wait = b.between(wait*3/4, wait*5/4)
		if time.Now().Add(wait).After(deadline) || !sleep(ctx, wait) {
			return a, false
		}
	}
}

// reserve makes one attempt. When there is no clear answer it repeats the same request with the same
// key, which is safe because the shop answers a repeated key with the original result.
func (b *buyer) reserve(ctx context.Context) answer {
	key, path := b.newKey(), "/sales/"+b.saleID+"/reserve"
	send := func() answer { return b.client.send(ctx, history.OpReserve, "POST", path, b, key) }

	var a answer
	if b.rng.Float64() < b.habits.DoubleClick {
		second := make(chan answer, 1)
		go func() { second <- send() }()
		a = send()
		if other := <-second; unclear(a) {
			a = other
		}
	} else {
		a = send()
	}
	for range b.habits.MaxResends {
		if !unclear(a) || !sleep(ctx, b.between(b.habits.ResendMin, b.habits.ResendMax)) {
			break
		}
		a = send()
	}
	return a
}

func (b *buyer) cancel(ctx context.Context, orderID string) {
	for range b.habits.MaxResends + 1 {
		a := b.client.send(ctx, history.OpCancel, "DELETE", "/orders/"+orderID, b, "")
		if !unclear(a) || !sleep(ctx, b.between(b.habits.ResendMin, b.habits.ResendMax)) {
			return
		}
	}
}

func unclear(a answer) bool { return a.Outcome == history.Unknown || a.Outcome == history.Busy }
