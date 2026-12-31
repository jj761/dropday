//go:build integration

package payments_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"dropday/internal/audit"
	"dropday/internal/mailsink"
	"dropday/internal/payfake"
	"dropday/internal/sales"
)

const (
	modelSequences = 200
	modelSteps     = 50
	modelAtOnce    = 12 // mostly waiting for the database to answer, not computing
	modelUnits     = 3
	modelUsers     = 6
)

// action is one random step. Names go into the failure report, so that a failing sequence can be read.
type action struct {
	name string
	do   func(l *lab) error
}

func job(name string, run func(*lab) (int, error)) action {
	return action{name, func(l *lab) error { _, err := run(l); return err }}
}

// chooseAction picks from everything that buyers, the provider, the workers and time can do.
func chooseAction(rng *rand.Rand, held map[string]string) action {
	user := fmt.Sprint("user", rng.IntN(modelUsers))
	switch n := rng.IntN(100); {
	case n < 25:
		return action{"reserve " + user, func(l *lab) error {
			if r := l.reserve(user); r.OrderID != "" {
				held[user] = r.OrderID
			} else if r.code != 409 {
				return fmt.Errorf("reserve: %s", r)
			}
			return nil
		}}
	case n < 45:
		return action{"checkout " + user, func(l *lab) error {
			if held[user] == "" {
				return nil
			}
			// Sometimes the same request again, sometimes a new one.
			if r := l.checkout(user, held[user], fmt.Sprint(held[user], "-", rng.IntN(2))); r.code >= 500 {
				return fmt.Errorf("checkout: %s", r)
			}
			return nil
		}}
	case n < 49:
		return action{"cancel " + user, func(l *lab) error {
			if held[user] == "" {
				return nil
			}
			if r := l.cancel(user, held[user]); r.code >= 500 {
				return fmt.Errorf("cancel: %s", r)
			}
			return nil
		}}
	case n < 58:
		d := time.Duration(1+rng.IntN(45)) * time.Second
		if rng.IntN(4) == 0 {
			d += 45 * time.Second // past every deadline
		}
		return action{"wait " + d.String(), func(l *lab) error { l.pass(d); return nil }}
	case n < 66:
		s := randomFaults(rng)
		mail := mailsink.Faults{Error5xx: float64(rng.IntN(2)), LoseAnswer: float64(rng.IntN(2))}
		raw, _ := json.Marshal(s)
		return action{fmt.Sprintf("faults %s, mail %+v", raw, mail), func(l *lab) error {
			l.mail.Set(mail)
			return l.provider.Set(s)
		}}
	case n < 74:
		return job("provider decides", func(l *lab) (int, error) { return l.provider.Finalize(ctx) })
	case n < 82:
		return job("webhooks", func(l *lab) (int, error) { return l.provider.Deliver(ctx) })
	case n < 87:
		return job("sweeper", func(l *lab) (int, error) { return l.sweep(ctx) })
	case n < 94:
		return job("reconciler", func(l *lab) (int, error) { return l.pay.Reconcile(ctx) })
	case n < 97:
		return job("outbox", func(l *lab) (int, error) { return l.relay(ctx) })
	default:
		return job("refund reconciler", func(l *lab) (int, error) { return l.pay.ReconcileRefunds(ctx) })
	}
}

func randomFaults(rng *rand.Rand) payfake.Settings {
	sometimes := func(p float64) float64 {
		if rng.IntN(3) == 0 {
			return p
		}
		return 0
	}
	s := payfake.Settings{
		DeclineRate: sometimes(0.5), CreateDropBefore: sometimes(0.5), CreateDropAfter: sometimes(0.5), Error5xx: sometimes(0.3),
		WebhookDuplicate: sometimes(0.7), WebhookDrop: sometimes(0.7), Outage: rng.IntN(5) == 0,
	}
	if rng.IntN(2) == 0 {
		s.WebhookDelayMS.Max = 60_000
		s.ProcessingDelayMS.Max = 60_000
	}
	return s
}

// play runs the first steps of a sequence and returns what they were. The audit looks at the stock
// after every step, and at the money and the mail once everything has settled.
func play(l *lab, seed uint64, steps int) (log []string, r audit.Report, err error) {
	rng := rand.New(rand.NewPCG(seed, 0)) // #nosec G404 -- a failing sequence must be repeatable
	l.wipe()
	l.faults(nil)
	l.mail.Set(mailsink.Faults{})
	l.open(modelUnits, []string{sales.UnitRows, sales.SingleRow}[seed%2])
	held := map[string]string{}
	for range steps {
		a := chooseAction(rng, held)
		log = append(log, a.name)
		if err := a.do(l); err != nil {
			return log, r, err
		}
		if r, err = audit.Live(ctx, l.shop, l.sale); err != nil || len(r.Violations) > 0 {
			return log, r, broken(r, err)
		}
	}
	if err := l.settle(); err != nil {
		return append(log, "settle"), r, err
	}
	r, err = l.final()
	return append(log, "settle"), r, broken(r, err)
}

func broken(r audit.Report, err error) error {
	if err == nil && len(r.Violations) > 0 {
		return fmt.Errorf("violations: %+v", r.Violations)
	}
	return err
}

// TestRandomSequences lets buyers, faults, workers and time act in random order, and checks that no
// order of events can break an invariant.
func TestRandomSequences(t *testing.T) {
	t.Parallel()
	quiet(t)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		seeds = make(chan uint64)
		total audit.Coverage
		ends  = map[string]int{}
	)
	for range modelAtOnce {
		l := newLab(t, 7)
		wg.Go(func() {
			for seed := range seeds {
				log, r, err := play(l, seed, modelSteps)
				if err != nil {
					reportShortest(l, seed, log, err)
					continue
				}
				mu.Lock()
				add(&total, r.Coverage)
				for status, n := range r.Orders {
					ends[status] += n
				}
				mu.Unlock()
			}
		})
	}
	for seed := range uint64(modelSequences) {
		seeds <- seed
	}
	close(seeds)
	wg.Wait()
	t.Logf("orders ended as %v, recovery paths %+v", ends, total)
	// A path that was never taken has not been tested.
	if c := total; c.ExpiredHolds*c.Cancellations*c.DuplicateWebhooks*c.DroppedWebhooks*c.AmbiguousCreates*c.CreatesNeverMade*
		c.DeadlineCancels*c.UnresolvedReleases*c.Refunds*c.OutboxRetries*c.DuplicateMails == 0 {
		t.Errorf("some recovery path was never needed: %+v", c)
	}
}

func add(total, one *audit.Coverage) {
	total.ExpiredHolds += one.ExpiredHolds
	total.Cancellations += one.Cancellations
	total.DuplicateWebhooks += one.DuplicateWebhooks
	total.DroppedWebhooks += one.DroppedWebhooks
	total.AmbiguousCreates += one.AmbiguousCreates
	total.CreatesNeverMade += one.CreatesNeverMade
	total.DeadlineCancels += one.DeadlineCancels
	total.UnresolvedReleases += one.UnresolvedReleases
	total.Refunds += one.Refunds
	total.OutboxRetries += one.OutboxRetries
	total.Replays += one.Replays
	total.DuplicateMails += one.DuplicateMails
}

// reportShortest looks for the shortest beginning of the sequence that also fails.
func reportShortest(l *lab, seed uint64, log []string, err error) {
	for steps := 1; steps < min(len(log), modelSteps); steps++ {
		if shorter, _, e := play(l, seed, steps); e != nil {
			log, err = shorter, e
			break
		}
	}
	l.t.Errorf("seed %d fails after %d steps:\n  %s\n%v", seed, len(log), strings.Join(log, "\n  "), err)
}

// quiet hides the warnings about faults that this test causes by the thousand.
func quiet(t *testing.T) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
}
