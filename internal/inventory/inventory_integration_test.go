//go:build integration

package inventory_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"dropday/internal/db"
	"dropday/internal/inventory"
	"dropday/internal/orders"
	"dropday/internal/sales"
	"dropday/internal/testdb"

	"github.com/jackc/pgx/v5"
)

var ctx = context.Background()

// noRecorder does no extra work in the transaction of a reservation.
type noRecorder struct{}

func (noRecorder) Before(context.Context, pgx.Tx) error                  { return nil }
func (noRecorder) After(context.Context, pgx.Tx, inventory.Result) error { return nil }

func newSale(t *testing.T, d *db.DB, id, strategy string, units int) (sales.Sale, inventory.Strategy) {
	t.Helper()
	var sale sales.Sale
	inTx(t, d, func(tx pgx.Tx) error {
		err := sales.Create(ctx, tx, sales.New{ID: id, Name: "Test", TotalUnits: units, PriceCents: 100, Strategy: strategy,
			PerUserLimit: 1, ReservationTTL: time.Hour, PaymentWindow: time.Minute})
		if err != nil {
			return err
		}
		sale, err = sales.Get(ctx, tx, id)
		return err
	})
	s, err := inventory.For(strategy, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return sale, s
}

func inTx(t *testing.T, d *db.DB, fn func(pgx.Tx) error) {
	t.Helper()
	if err := d.WithTx(ctx, pgx.ReadCommitted, fn); err != nil {
		t.Fatal(err)
	}
}

// reserve tries again when the database is busy, as a client would.
func reserve(t *testing.T, d *db.DB, s inventory.Strategy, sale sales.Sale, user string) inventory.Result {
	t.Helper()
	for {
		r, err := inventory.Reserve(ctx, d, s, sale, user, noRecorder{})
		if errors.Is(err, db.ErrBusy) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Errorf("reserve for %s: %v", user, err)
		}
		return r
	}
}

func count(t *testing.T, d *db.DB, sql string, args ...any) (n int) {
	t.Helper()
	if err := d.Pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// doubleSold counts units that more than one live order points to.
func doubleSold(t *testing.T, d *db.DB, saleID string) int {
	return count(t, d, `SELECT count(*) FROM (SELECT 1 FROM orders
		WHERE sale_id = $1 AND status IN ('reserved', 'payment_pending', 'paid')
		GROUP BY unit_id HAVING count(*) > 1) x`, saleID)
}

// storm sends every buyer at once and returns how many were given a unit.
func storm(t *testing.T, d *db.DB, s inventory.Strategy, sale sales.Sale, buyers int) int {
	t.Helper()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		won   int
		start = make(chan struct{})
	)
	for i := range buyers {
		wg.Go(func() {
			<-start
			if r := reserve(t, d, s, sale, fmt.Sprintf("u%d", i)); r.Outcome == inventory.Reserved {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	return won
}

func TestStormNeverOversells(t *testing.T) {
	for _, strategy := range []string{sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale, s := newSale(t, d, "s", strategy, 50)
			if won := storm(t, d, s, sale, 500); won != 50 {
				t.Errorf("%d buyers got a unit, want 50", won)
			}
			if n := doubleSold(t, d, "s"); n != 0 {
				t.Errorf("%d units were sold twice", n)
			}
			if n := count(t, d, `SELECT count(*) FROM units u JOIN orders o ON o.id = u.order_id AND o.unit_id = u.id
				WHERE u.status = 'reserved' AND o.status = 'reserved'`); n != 50 {
				t.Errorf("%d units and orders agree with each other, want 50", n)
			}
		})
	}
}

// If the naive strategy never oversold, comparing the others with it would prove nothing.
func TestStormOversellsWithNaive(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	for try := range 20 {
		sale, s := newSale(t, d, fmt.Sprintf("s%d", try), sales.Naive, 50)
		storm(t, d, s, sale, 500)
		if n := doubleSold(t, d, sale.ID); n > 0 {
			t.Logf("try %d: %d units were sold more than once", try+1, n)
			return
		}
	}
	t.Fatal("naive never oversold in 20 tries")
}

func TestOneUnitPerUser(t *testing.T) {
	for _, strategy := range []string{sales.Naive, sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale, s := newSale(t, d, "s", strategy, 50)
			results := make([]inventory.Result, 20)
			var wg sync.WaitGroup
			for i := range results {
				wg.Go(func() { results[i] = reserve(t, d, s, sale, "same-user") })
			}
			wg.Wait()
			reserved := 0
			for _, r := range results {
				if r.Outcome == inventory.Reserved {
					reserved++
				}
				if r.Order.ID != results[0].Order.ID {
					t.Errorf("the user was shown two different orders")
				}
			}
			if reserved != 1 {
				t.Errorf("%d requests created an order, want 1", reserved)
			}
		})
	}
}

// A locked unit is skipped, but its holder may still roll back. So the answer must not be "sold out".
func TestLockedUnitIsNotSoldOut(t *testing.T) {
	d := testdb.New(t)
	sale, s := newSale(t, d, "s", sales.UnitRows, 1)

	lock, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(ctx, `SELECT 1 FROM units WHERE sale_id = 's' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if r := reserve(t, d, s, sale, "u1"); r.Outcome != inventory.Unavailable {
		t.Fatalf("outcome while the unit is locked = %s, want unavailable", r.Outcome)
	}
	if n := count(t, d, `SELECT count(*) FROM orders`); n != 0 {
		t.Fatalf("%d orders were left behind by failed attempts", n)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if r := reserve(t, d, s, sale, "u1"); r.Outcome != inventory.Reserved {
		t.Fatalf("outcome after the lock is gone = %s, want reserved", r.Outcome)
	}
}

func TestHeldThenSoldThenFinal(t *testing.T) {
	for _, strategy := range []string{sales.Naive, sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale, s := newSale(t, d, "s", strategy, 1)
			first := reserve(t, d, s, sale, "u1")

			// Naive trusts its counter, so it calls a unit that is only held "sold out".
			want := inventory.Unavailable
			if strategy == sales.Naive {
				want = inventory.SoldOut
			}
			if r := reserve(t, d, s, sale, "u2"); r.Outcome != want {
				t.Fatalf("while held: %s, want %s", r.Outcome, want)
			}
			inTx(t, d, func(tx pgx.Tx) error {
				if err := s.MarkSold(ctx, tx, sale, first.Order); err != nil {
					return err
				}
				return orders.SetStatus(ctx, tx, first.Order.ID, orders.Paid)
			})
			if r := reserve(t, d, s, sale, "u2"); r.Outcome != inventory.SoldOut {
				t.Fatalf("after the sale: %s, want sold_out", r.Outcome)
			}
			after, err := sales.Get(ctx, d.Pool, "s")
			if err != nil {
				t.Fatal(err)
			}
			if after.FinalSoldOut != (strategy != sales.Naive) {
				t.Errorf("final_sold_out = %v", after.FinalSoldOut)
			}
		})
	}
}

func TestReleaseMakesTheUnitAvailableAgain(t *testing.T) {
	for _, strategy := range []string{sales.Naive, sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale, s := newSale(t, d, "s", strategy, 1)
			for i := range 3 {
				r := reserve(t, d, s, sale, fmt.Sprintf("u%d", i))
				if r.Outcome != inventory.Reserved {
					t.Fatalf("round %d: %s", i, r.Outcome)
				}
				inTx(t, d, func(tx pgx.Tx) error {
					if err := s.Release(ctx, tx, sale, r.Order); err != nil {
						return err
					}
					return orders.SetStatus(ctx, tx, r.Order.ID, orders.Cancelled)
				})
			}
			if n := count(t, d, `SELECT remaining FROM stock`); strategy != sales.UnitRows && n != 1 {
				t.Errorf("counter = %d, want 1", n)
			}
		})
	}
}

func TestChangingSomeoneElsesUnitFails(t *testing.T) {
	for _, strategy := range []string{sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale, s := newSale(t, d, "s", strategy, 2)
			mine, theirs := reserve(t, d, s, sale, "u1"), reserve(t, d, s, sale, "u2")
			wrong := mine.Order
			wrong.UnitID = theirs.Order.UnitID
			for name, change := range map[string]func(context.Context, pgx.Tx, sales.Sale, orders.Order) error{
				"release": s.Release, "sell": s.MarkSold,
			} {
				err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error { return change(ctx, tx, sale, wrong) })
				if !errors.Is(err, inventory.ErrBrokenInvariant) {
					t.Errorf("%s: err = %v, want ErrBrokenInvariant", name, err)
				}
			}
			if n := count(t, d, `SELECT count(*) FROM units WHERE status = 'reserved'`); n != 2 {
				t.Errorf("%d units still reserved, want 2", n)
			}
		})
	}
}

// The search starts at a random unit, so it has to wrap around to find the ones before it.
func TestEveryUnitCanBeFound(t *testing.T) {
	d := testdb.New(t)
	sale, s := newSale(t, d, "s", sales.UnitRows, 30)
	for i := range 30 {
		if r := reserve(t, d, s, sale, fmt.Sprintf("u%d", i)); r.Outcome != inventory.Reserved {
			t.Fatalf("buyer %d: %s, but units were left", i, r.Outcome)
		}
	}
}
