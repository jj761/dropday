//go:build integration

package sales_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"dropday/internal/db"
	"dropday/internal/sales"
	"dropday/internal/testdb"

	"github.com/jackc/pgx/v5"
)

func valid() sales.New {
	return sales.New{ID: "s1", Name: "Northfield Runner '26", TotalUnits: 5, PriceCents: 100, Strategy: sales.UnitRows,
		PerUserLimit: 1, StartsIn: time.Minute, ReservationTTL: 2 * time.Minute, PaymentWindow: time.Minute}
}

func create(d *db.DB, n sales.New) error {
	return d.WithTx(context.Background(), pgx.ReadCommitted, func(tx pgx.Tx) error {
		return sales.Create(context.Background(), tx, n)
	})
}

func TestCreateGetDelete(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	if err := create(d, valid()); err != nil {
		t.Fatal(err)
	}
	s, err := sales.Get(ctx, d.Pool, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalUnits != 5 || s.ReservationTTL != 2*time.Minute || s.PaymentWindow != time.Minute {
		t.Fatalf("unexpected sale: %+v", s)
	}
	if s.StartsIn < 50*time.Second || s.StartsIn > time.Minute {
		t.Fatalf("StartsIn = %v, want just under a minute", s.StartsIn)
	}
	var units, remaining int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), (SELECT remaining FROM stock WHERE sale_id='s1')
		FROM units WHERE sale_id='s1' AND status='available'`).Scan(&units, &remaining); err != nil {
		t.Fatal(err)
	}
	if units != 5 || remaining != 5 {
		t.Fatalf("units = %d, remaining = %d, want 5 and 5", units, remaining)
	}
	if err := create(d, valid()); !errors.Is(err, sales.ErrExists) {
		t.Fatalf("second create: %v, want ErrExists", err)
	}
	del := func(tx pgx.Tx) error { return sales.Delete(ctx, tx, "s1") }
	if err := d.WithTx(ctx, pgx.ReadCommitted, del); err != nil {
		t.Fatal(err)
	}
	if err := d.WithTx(ctx, pgx.ReadCommitted, del); !errors.Is(err, sales.ErrNotFound) {
		t.Fatalf("second delete: %v, want ErrNotFound", err)
	}
	if _, err := sales.Get(ctx, d.Pool, "s1"); !errors.Is(err, sales.ErrNotFound) {
		t.Fatalf("get after delete: %v, want ErrNotFound", err)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	d := testdb.New(t)
	for name, change := range map[string]func(*sales.New){
		"id":       func(n *sales.New) { n.ID = "No Spaces" },
		"name":     func(n *sales.New) { n.Name = "" },
		"units":    func(n *sales.New) { n.TotalUnits = 0 },
		"price":    func(n *sales.New) { n.PriceCents = 0 },
		"strategy": func(n *sales.New) { n.Strategy = "magic" },
		"limit":    func(n *sales.New) { n.PerUserLimit = 2 },
		"ttl":      func(n *sales.New) { n.ReservationTTL = 0 },
	} {
		n := valid()
		change(&n)
		if err := create(d, n); !errors.Is(err, sales.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// A broken shop never settles, so its sale is removed while a job is still at work on it.
func TestDeleteWaitsForAJob(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	if err := create(d, valid()); err != nil {
		t.Fatal(err)
	}
	const order = "01900000-0000-7000-8000-000000000001"
	if _, err := d.Pool.Exec(ctx, `INSERT INTO orders (id, sale_id, user_id, status, amount_cents, reserved_until)
		VALUES ($1, 's1', 'ben', 'refund_pending', 100, now())`, order); err != nil {
		t.Fatal(err)
	}
	job, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := job.Exec(ctx, `INSERT INTO refunds (order_id, provider_key, status) VALUES ($1, 'k', 'requested')`, order); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() {
		deleted <- d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error { return sales.Delete(ctx, tx, "s1") })
	}()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := job.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Errorf("delete: %v", err)
	}
}
