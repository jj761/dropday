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
	DoublePay   float64 // chance of sending the same checkout twice at once
	SecondTab   float64 // chance of asking for another unit while already holding one
	TryAgain    float64 // chance of starting over after a declined payment

	Patience             time.Duration // how long to keep trying for a unit
	MaxWait              time.Duration // longest pause between two attempts
	PollMin, PollMax     time.Duration // waiting for the sale to open
	ResendMin, ResendMax time.Duration // after "busy" or no answer at all
	MaxResends           int
	ThinkMin, ThinkMax   time.Duration // holding a unit before deciding
	StatusEvery          time.Duration // looking whether the payment went through
	StatusPatience       time.Duration // how long to keep looking; the shop decides long before

	// Rounds, if set, replaces the usual visit. The buyer reserves and cancels over and over, up to this
	// many times, and never pays. That gives the order checker much to look at with few buyers.
	Rounds int
}

// Hurried returns the same habits with every human pause this many times shorter.
func (h Habits) Hurried(times float64) Habits {
	for _, d := range []*time.Duration{&h.Patience, &h.MaxWait, &h.ThinkMin, &h.ThinkMax, &h.StatusPatience} {
		*d = time.Duration(float64(*d) / times)
	}
	return h
}

// CheckerHabits is the crowd whose history the order checker reads. Holds last seconds, not moments, so
// that the units run out and replicas die while requests are on their way.
var CheckerHabits = func() Habits {
	h := DefaultHabits
	h.Rounds, h.Cancel = 6, 0.4
	h.ThinkMin, h.ThinkMax = 0, 6*time.Second
	h.ResendMin, h.ResendMax = 100*time.Millisecond, 500*time.Millisecond
	return h
}()

// DefaultHabits is the crowd used in the experiments.
var DefaultHabits = Habits{
	DoubleClick: 0.03, Abandon: 0.12, Cancel: 0.04, DoublePay: 0.02, SecondTab: 0.01, TryAgain: 0.5,
	Patience: 120 * time.Second, MaxWait: 8 * time.Second,
	PollMin: time.Second, PollMax: 2 * time.Second,
	ResendMin: 500 * time.Millisecond, ResendMax: 2 * time.Second, MaxResends: 6,
	ThinkMin: 3 * time.Second, ThinkMax: 60 * time.Second,
	StatusEvery: 2 * time.Second, StatusPatience: 10 * time.Minute,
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
	if b.habits.Rounds > 0 {
		b.reserveAndCancel(ctx)
		return
	}
	for {
		held, ok := b.getUnit(ctx)
		if ok && b.rng.Float64() < b.habits.SecondTab {
			b.reserve(ctx)
		}
		if !ok || !sleep(ctx, b.between(b.habits.ThinkMin, b.habits.ThinkMax)) {
			return
		}
		switch roll := b.rng.Float64(); {
		case roll < b.habits.Abandon:
			return // the hold runs out by itself
		case roll < b.habits.Abandon+b.habits.Cancel:
			b.cancel(ctx, held.OrderID)
			return
		}
		if b.pay(ctx, held.OrderID) != history.PaymentFailed || b.rng.Float64() >= b.habits.TryAgain {
			return
		}
	}
}

// reserveAndCancel asks for a unit again and again. Someone who has one gives it back now and then, or
// asks once more and should hear that they already have it.
func (b *buyer) reserveAndCancel(ctx context.Context) {
	for range b.habits.Rounds {
		a := b.reserve(ctx)
		if !sleep(ctx, b.between(b.habits.ThinkMin, b.habits.ThinkMax)) {
			return
		}
		if a.OrderID != "" && b.rng.Float64() < b.habits.Cancel {
			b.cancel(ctx, a.OrderID)
		}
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
	return b.insist(ctx, b.habits.DoubleClick, func() answer {
		return b.client.send(ctx, history.OpReserve, "POST", path, b, key, "")
	})
}

// insist sends a request, sometimes twice at once, and again for as long as there is no clear answer.
func (b *buyer) insist(ctx context.Context, twice float64, send func() answer) answer {
	var a answer
	if b.rng.Float64() < twice {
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

// pay checks out and then watches the order until it is decided. It returns the last status seen.
func (b *buyer) pay(ctx context.Context, orderID string) string {
	key, path := b.newKey(), "/orders/"+orderID
	a := b.insist(ctx, b.habits.DoublePay, func() answer {
		return b.client.send(ctx, history.OpCheckout, "POST", path+"/checkout", b, key, orderID)
	})
	deadline := time.Now().Add(b.habits.StatusPatience)
	// Without a clear answer the order may be in payment or not, so looking is the only way to know.
	for a.Outcome == history.PaymentPending || unclear(a) {
		if time.Now().After(deadline) || !sleep(ctx, b.habits.StatusEvery) {
			break
		}
		a = b.client.send(ctx, history.OpStatus, "GET", path, b, "", orderID)
	}
	return a.Outcome
}

func (b *buyer) cancel(ctx context.Context, orderID string) {
	for range b.habits.MaxResends + 1 {
		a := b.client.send(ctx, history.OpCancel, "DELETE", "/orders/"+orderID, b, "", orderID)
		if !unclear(a) || !sleep(ctx, b.between(b.habits.ResendMin, b.habits.ResendMax)) {
			return
		}
	}
}

func unclear(a answer) bool { return a.Outcome == history.Unknown || a.Outcome == history.Busy }
