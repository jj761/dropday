//go:build integration

package orders_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"dropday/internal/orders"
	"dropday/internal/sales"
	"dropday/internal/testdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestOrderStorage(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	var o orders.Order
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		if err := sales.Create(ctx, tx, sales.New{ID: "s", Name: "S", TotalUnits: 2, PriceCents: 700, Strategy: sales.UnitRows,
			PerUserLimit: 1, ReservationTTL: time.Second, PaymentWindow: time.Second}); err != nil {
			return err
		}
		sale, err := sales.Get(ctx, tx, "s")
		if err != nil {
			return err
		}
		if o, err = orders.Insert(ctx, tx, sale, "u1", nil); err != nil {
			return err
		}
		return orders.SetUnit(ctx, tx, o.ID, 2)
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := orders.FindLive(ctx, d.Pool, "s", "u1")
	if err != nil || live.ID != o.ID || live.UnitID == nil || *live.UnitID != 2 || live.AmountCents != 700 {
		t.Fatalf("live order = %+v, %v", live, err)
	}
	if _, err := orders.Get(ctx, d.Pool, uuid.New()); !errors.Is(err, orders.ErrNotFound) {
		t.Fatalf("unknown order: %v", err)
	}

	claim := func() (n int) {
		if err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
			expired, err := orders.ClaimExpired(ctx, tx, 10)
			n = len(expired)
			for _, e := range expired {
				if err := orders.SetStatus(ctx, tx, e.ID, orders.Expired); err != nil {
					return err
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := claim(); n != 0 {
		t.Fatalf("claimed %d orders before their hold ended", n)
	}
	if _, err := d.Pool.Exec(ctx, `UPDATE orders SET reserved_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n := claim(); n != 1 {
		t.Fatalf("claimed %d expired orders, want 1", n)
	}
	if _, err := orders.FindLive(ctx, d.Pool, "s", "u1"); !errors.Is(err, orders.ErrNotFound) {
		t.Fatalf("expired order still counts as live: %v", err)
	}
}
