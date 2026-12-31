//go:build integration

package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"dropday/internal/audit"
	"dropday/internal/db"
	"dropday/internal/inventory"
	"dropday/internal/jobs"
	"dropday/internal/sales"
	"dropday/internal/testdb"

	"github.com/jackc/pgx/v5"
)

var ctx = context.Background()

func fillSale(t *testing.T, d *db.DB, strategy string, units int, ttl time.Duration) sales.Sale {
	t.Helper()
	var sale sales.Sale
	if err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		err := sales.Create(ctx, tx, sales.New{ID: "s", Name: "S", TotalUnits: units, PriceCents: 1, Strategy: strategy,
			PerUserLimit: 1, ReservationTTL: ttl, PaymentWindow: time.Second})
		if err != nil {
			return err
		}
		sale, err = sales.Get(ctx, tx, "s")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := inventory.For(strategy, inventory.Options{})
	for i := range units {
		r, err := inventory.Reserve(ctx, d, s, sale, fmt.Sprintf("u%d", i), inventory.NoRecorder{})
		if err != nil || r.Outcome != inventory.Reserved {
			t.Fatalf("reserve %d: %v %v", i, r.Outcome, err)
		}
	}
	return sale
}

func TestSeveralSweepersShareTheWork(t *testing.T) {
	for _, strategy := range []string{sales.Naive, sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			d := testdb.New(t)
			sale := fillSale(t, d, strategy, 40, time.Millisecond)
			time.Sleep(10 * time.Millisecond)
			var (
				wg    sync.WaitGroup
				mu    sync.Mutex
				total int
			)
			for range 4 {
				wg.Go(func() {
					n, err := jobs.ExpireHolds(d, inventory.Options{})(ctx)
					if err != nil {
						t.Error(err)
					}
					mu.Lock()
					total += n
					mu.Unlock()
				})
			}
			wg.Wait()
			if total != 40 {
				t.Errorf("sweepers expired %d orders in total, want each of the 40 once", total)
			}
			r, err := audit.Final(ctx, audit.Sources{Shop: d}, sale.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Violations) != 0 || r.Units["available"] != 40 || r.Orders["expired"] != 40 {
				t.Errorf("after the sweep: %+v", r)
			}
		})
	}
}

// Orders that contradict the stock come first in the queue here, and there are more of them than fit into one batch.
func TestBrokenOrdersDoNotBlockTheOthers(t *testing.T) {
	const units, broken = 620, 600
	d := testdb.New(t)
	fillSale(t, d, sales.UnitRows, units, time.Millisecond)
	if _, err := d.Pool.Exec(ctx, `
		WITH b AS (SELECT id FROM orders ORDER BY id LIMIT $1),
		u AS (UPDATE units SET order_id = gen_random_uuid() WHERE order_id IN (SELECT id FROM b))
		UPDATE orders SET reserved_until = reserved_until - interval '1 hour' WHERE id IN (SELECT id FROM b)`, broken); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	n, err := jobs.ExpireHolds(d, inventory.Options{})(ctx)
	if n != units-broken || !errors.Is(err, inventory.ErrBrokenInvariant) {
		t.Errorf("ended %d holds, err = %v; want %d and a report about the broken ones", n, err, units-broken)
	}
	var left, free int
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM orders WHERE status = 'reserved'),
		(SELECT count(*) FROM units WHERE status = 'available')`).Scan(&left, &free); err != nil {
		t.Fatal(err)
	}
	if left != broken || free != units-broken {
		t.Errorf("%d orders are left and %d units are free, want %d and %d", left, free, broken, units-broken)
	}
}

func TestSweeperLeavesRunningHoldsAlone(t *testing.T) {
	d := testdb.New(t)
	fillSale(t, d, sales.UnitRows, 3, time.Hour)
	if n, err := jobs.ExpireHolds(d, inventory.Options{})(ctx); n != 0 || err != nil {
		t.Fatalf("expired %d, err %v", n, err)
	}
}

func TestOldKeysAreDeleted(t *testing.T) {
	d := testdb.New(t)
	if _, err := d.Pool.Exec(ctx, `INSERT INTO idempotency_keys (user_id, key, endpoint, request_hash, response_status, response_body, created_at)
		VALUES ('u', 'old', 'e', '', 200, '{}', now() - interval '25 hours'), ('u', 'new', 'e', '', 200, '{}', now())`); err != nil {
		t.Fatal(err)
	}
	if n, err := jobs.DeleteOldKeys(d)(ctx); n != 1 || err != nil {
		t.Fatalf("deleted %d, err %v; want only the old one", n, err)
	}
}

func TestLoopSurvivesErrorsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(ctx)
	calls := 0
	jobs.Loop(ctx, "test", time.Millisecond, func(context.Context) (int, error) {
		if calls++; calls == 3 {
			cancel()
		}
		return 0, fmt.Errorf("round %d", calls)
	})
	if calls != 3 {
		t.Fatalf("calls = %d", calls)
	}
}
