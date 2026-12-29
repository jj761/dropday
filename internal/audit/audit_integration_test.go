//go:build integration

package audit_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dropday/internal/audit"
	"dropday/internal/db"
	"dropday/internal/testdb"
)

var ctx = context.Background()

// A healthy sale: units 1 and 4 are free, unit 2 is held, unit 3 is sold, and one old order expired.
const healthy = `
INSERT INTO sales (id, name, total_units, price_cents, strategy, starts_at) VALUES ('s', 'S', 4, 1, 'unit_rows', now());
INSERT INTO orders (id, sale_id, user_id, unit_id, status, amount_cents, reserved_until) VALUES
  ('00000000-0000-0000-0000-00000000000a', 's', 'anna', 2, 'reserved', 1, now()),
  ('00000000-0000-0000-0000-00000000000b', 's', 'ben',  3, 'paid',     1, now()),
  ('00000000-0000-0000-0000-00000000000c', 's', 'cleo', 1, 'expired',  1, now());
INSERT INTO units (sale_id, id, status, order_id) VALUES
  ('s', 1, 'available', NULL),
  ('s', 2, 'reserved', '00000000-0000-0000-0000-00000000000a'),
  ('s', 3, 'sold',     '00000000-0000-0000-0000-00000000000b'),
  ('s', 4, 'available', NULL);`

func load(t *testing.T, damage string) *db.DB {
	t.Helper()
	d := testdb.New(t)
	if _, err := d.Pool.Exec(ctx, healthy+damage); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestHealthySaleHasNoViolations(t *testing.T) {
	r, err := audit.Live(ctx, load(t, ""), "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Violations) != 0 || r.Oversold != 0 || r.Units["available"] != 2 || r.Orders["paid"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

// Every kind of damage must be found, described, and blamed on the right invariant only.
func TestDamageIsFound(t *testing.T) {
	const order = `INSERT INTO orders (id, sale_id, user_id, unit_id, status, amount_cents, reserved_until) VALUES `
	for name, c := range map[string]struct {
		damage, invariant, detail string
		oversold                  int
	}{
		"unit lost": {`DELETE FROM units WHERE id = 4`, "I1", "available 1 + reserved 1 + sold 1 = 3 units, expected 4", 0},
		"unit sold twice": {order + `('00000000-0000-0000-0000-00000000000d', 's', 'dora', 2, 'reserved', 1, now())`,
			"I2", "unit 2 is held by 2 live orders: 00000000-0000-0000-0000-00000000000a, 00000000-0000-0000-0000-00000000000d", 1},
		"paid but not sold":    {`UPDATE units SET status = 'reserved' WHERE id = 3`, "I2", "is paid for unit 3, but the unit is reserved", 0},
		"held but free":        {`UPDATE units SET status = 'available', order_id = NULL WHERE id = 2`, "I2", "is reserved for unit 2, but the unit is available", 0},
		"order without a unit": {order + `('00000000-0000-0000-0000-00000000000d', 's', 'dora', NULL, 'reserved', 1, now())`, "I2", "unit none", 0},
		"unit kept by an ended order": {`UPDATE units SET status = 'reserved', order_id = '00000000-0000-0000-0000-00000000000c' WHERE id = 1`,
			"I2", "unit 1 is reserved for order 00000000-0000-0000-0000-00000000000c, which is expired", 0},
		"two orders for one user": {`DROP INDEX orders_one_live_per_user; ` +
			order + `('00000000-0000-0000-0000-00000000000d', 's', 'anna', 4, 'reserved', 1, now());
			UPDATE units SET status = 'reserved', order_id = '00000000-0000-0000-0000-00000000000d' WHERE id = 4`,
			"I3", "user anna has 2 live orders, the limit is 1", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, err := audit.Live(ctx, load(t, c.damage), "s")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, v := range r.Violations {
				if v.Invariant != c.invariant {
					t.Errorf("also blamed %s: %+v", v.Invariant, v)
				}
				found = found || strings.Contains(strings.Join(v.Samples, "\n"), c.detail)
			}
			if !found {
				t.Errorf("no violation says %q: %+v", c.detail, r.Violations)
			}
			if r.Oversold != c.oversold {
				t.Errorf("oversold = %d, want %d", r.Oversold, c.oversold)
			}
		})
	}
}

func TestFinalFindsUnfinishedOrders(t *testing.T) {
	r, err := audit.Final(ctx, audit.Sources{Shop: load(t, "")}, "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Violations) != 2 || r.Violations[0].Invariant != "I5" || r.Violations[1].Invariant != "I5" {
		t.Fatalf("violations = %+v, want the held order and its unit under I5", r.Violations)
	}
}

func TestCountIsNotLimitedToTheSamples(t *testing.T) {
	d := load(t, `
		INSERT INTO orders (id, sale_id, user_id, unit_id, status, amount_cents, reserved_until)
		SELECT gen_random_uuid(), 's', 'x' || g, NULL, 'reserved', 1, now() FROM generate_series(1, 30) g`)
	r, err := audit.Live(ctx, d, "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Violations) != 1 || r.Violations[0].Count != 30 || len(r.Violations[0].Samples) != 20 {
		t.Fatalf("violations = %+v", r.Violations)
	}
}

func TestUnknownSale(t *testing.T) {
	if _, err := audit.Live(ctx, testdb.New(t), "nope"); !errors.Is(err, audit.ErrNoSale) {
		t.Fatalf("err = %v", err)
	}
}
