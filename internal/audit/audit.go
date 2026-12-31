// Package audit checks the invariants from the outside. It shares no code with the shop's write path:
// it looks only at what is stored, and it never repairs anything.
package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dropday/internal/db"

	"github.com/jackc/pgx/v5"
)

const maxSamples = 20

// ErrNoSale means the sale to audit does not exist.
var ErrNoSale = errors.New("no such sale")

// Violation says which invariant is broken, how often, and gives some examples.
type Violation struct {
	Invariant string   `json:"invariant"`
	Check     string   `json:"check"`
	Count     int      `json:"count"`
	Samples   []string `json:"samples"`
}

// Report is the state of one sale at one moment.
type Report struct {
	Sale       string         `json:"sale"`
	At         time.Time      `json:"at"`
	StartsAt   time.Time      `json:"starts_at"`
	TotalUnits int            `json:"total_units"`
	Units      map[string]int `json:"units"`
	Orders     map[string]int `json:"orders"`
	// Oversold is the number of units promised to more than one live order at once.
	Oversold int `json:"oversold"`
	// DoubleCharged is the number of orders with more than one charge that was not refunded.
	DoubleCharged int `json:"double_charged"`
	// Stuck is the number of orders that should have ended more than a minute ago.
	Stuck      int         `json:"stuck"`
	Checked    []string    `json:"checked"` // the invariants this audit looked at
	Violations []Violation `json:"violations"`
	Coverage   *Coverage   `json:"coverage,omitempty"` // only in a final audit
}

// check is a query that returns one line of text per violation, plus the total in every row.
type check struct {
	invariant string
	name      string
	sql       string
}

const live = `('reserved', 'payment_pending', 'paid')`

const doubleSold = "unit held by several live orders"

var continuous = []check{
	{"I1", "units do not add up", `
		SELECT format('available %s + reserved %s + sold %s = %s units, expected %s', a, r, s, a + r + s, total), 1
		FROM (SELECT count(*) FILTER (WHERE status = 'available') a, count(*) FILTER (WHERE status = 'reserved') r,
		             count(*) FILTER (WHERE status = 'sold') s,
		             (SELECT total_units FROM sales WHERE id = $1) total
		      FROM units WHERE sale_id = $1) x
		WHERE a + r + s <> total`},

	// This groups by what the orders say, not by units.order_id. When two buyers take the same unit,
	// the unit only remembers the last one, but both orders still exist.
	{"I2", doubleSold, `
		SELECT format('unit %s is held by %s live orders: %s', unit_id, count(*), string_agg(id::text, ', ' ORDER BY id)),
		       count(*) OVER ()
		FROM orders WHERE sale_id = $1 AND status IN ` + live + ` AND unit_id IS NOT NULL
		GROUP BY unit_id HAVING count(*) > 1 ORDER BY unit_id LIMIT 20`},

	{"I2", "live order and its unit disagree", `
		SELECT format('order %s is %s for unit %s, but the unit is %s for order %s', o.id, o.status,
		              coalesce(o.unit_id::text, 'none'), coalesce(u.status, 'missing'), coalesce(u.order_id::text, 'none')),
		       count(*) OVER ()
		FROM orders o LEFT JOIN units u ON u.sale_id = o.sale_id AND u.id = o.unit_id
		WHERE o.sale_id = $1 AND o.status IN ` + live + `
		  AND (u.order_id IS DISTINCT FROM o.id
		       OR u.status IS DISTINCT FROM CASE WHEN o.status = 'paid' THEN 'sold' ELSE 'reserved' END)
		ORDER BY o.id LIMIT 20`},

	{"I2", "taken unit without a live order", `
		SELECT format('unit %s is %s for order %s, which is %s', u.id, u.status, coalesce(u.order_id::text, 'none'),
		              coalesce(o.status, 'missing')), count(*) OVER ()
		FROM units u LEFT JOIN orders o ON o.id = u.order_id
		WHERE u.sale_id = $1 AND u.status <> 'available' AND (o.status IS NULL OR o.status NOT IN ` + live + `)
		ORDER BY u.id LIMIT 20`},

	{"I3", "user over the limit", `
		SELECT format('user %s has %s live orders, the limit is %s', o.user_id, count(*), s.per_user_limit), count(*) OVER ()
		FROM orders o JOIN sales s ON s.id = o.sale_id
		WHERE o.sale_id = $1 AND o.status IN ` + live + `
		GROUP BY o.user_id, s.per_user_limit HAVING count(*) > s.per_user_limit ORDER BY o.user_id LIMIT 20`},
}

// These only hold once every hold and payment has been resolved.
var settled = []check{
	{"I5", "order never finished", `
		SELECT format('order %s is still %s', id, status), count(*) OVER ()
		FROM orders WHERE sale_id = $1 AND status IN ('reserved', 'payment_pending') ORDER BY id LIMIT 20`},
	{"I5", "unit never released", `
		SELECT format('unit %s is still reserved', id), count(*) OVER ()
		FROM units WHERE sale_id = $1 AND status = 'reserved' ORDER BY id LIMIT 20`},
}

// Live checks the invariants that must hold at every moment.
func Live(ctx context.Context, d *db.DB, sale string) (Report, error) {
	return run(ctx, d, sale, continuous, nil)
}

func run(ctx context.Context, d *db.DB, sale string, checks []check, also func(pgx.Tx) error) (Report, error) {
	var r Report
	// All queries must see the same instant. Otherwise a reservation that commits between two of
	// them would look like a violation.
	err := d.WithTx(ctx, pgx.RepeatableRead, func(tx pgx.Tx) error {
		r = Report{Sale: sale, Units: map[string]int{}, Orders: map[string]int{}, Violations: []Violation{}, Checked: []string{"I1", "I2", "I3"}}
		if err := r.fill(ctx, tx, checks); err != nil {
			return err
		}
		if also != nil {
			return also(tx)
		}
		return nil
	})
	return r, err
}

// fill sends all queries together, so that the transaction stays open for as short as possible.
func (r *Report) fill(ctx context.Context, tx pgx.Tx, checks []check) (err error) {
	var batch pgx.Batch
	batch.Queue(`SET TRANSACTION READ ONLY`)
	batch.Queue(`SELECT now(), starts_at, total_units FROM sales WHERE id = $1`, r.Sale)
	batch.Queue(`SELECT status, count(*) FROM units WHERE sale_id = $1 GROUP BY status`, r.Sale)
	batch.Queue(`SELECT status, count(*) FROM orders WHERE sale_id = $1 GROUP BY status`, r.Sale)
	batch.Queue(`
		SELECT count(*) FROM orders WHERE sale_id = $1 AND (
			status = 'reserved' AND reserved_until < now() - interval '1 minute' OR
			status = 'payment_pending' AND payment_deadline < now() - interval '1 minute')`, r.Sale)
	for _, c := range checks {
		batch.Queue(c.sql, r.Sale)
	}
	results := tx.SendBatch(ctx, &batch)
	defer func() { err = errors.Join(err, results.Close()) }()

	if _, err := results.Exec(); err != nil {
		return err
	}
	err = results.QueryRow().Scan(&r.At, &r.StartsAt, &r.TotalUnits)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoSale
	}
	if err != nil {
		return err
	}
	for _, into := range []map[string]int{r.Units, r.Orders} {
		if err := countByStatus(results, into); err != nil {
			return err
		}
	}
	if err := results.QueryRow().Scan(&r.Stuck); err != nil {
		return err
	}
	for _, c := range checks {
		v, err := c.read(results)
		if err != nil {
			return fmt.Errorf("check %q: %w", c.name, err)
		}
		if v.Count == 0 {
			continue
		}
		r.Violations = append(r.Violations, v)
		if c.name == doubleSold {
			r.Oversold = v.Count
		}
	}
	return nil
}

// doubleCharged counts the orders of a sale with more than one charge that was not given back. The
// provider does not know which sale an order belongs to, so the few suspects are looked up in the shop.
func doubleCharged(ctx context.Context, ledger, shop *db.DB, sale string) (int, error) {
	var suspects []string
	err := ledger.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, `
			SELECT i.order_id FROM intents i
			WHERE i.status = 'succeeded' AND NOT EXISTS (SELECT 1 FROM refunds r WHERE r.intent_id = i.id AND r.status = 'succeeded')
			GROUP BY i.order_id HAVING count(*) > 1`)
		if err != nil {
			return err
		}
		suspects, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil || len(suspects) == 0 {
		return 0, err
	}
	n := 0
	err = shop.WithConn(ctx, func(q db.Querier) error {
		return q.QueryRow(ctx, `SELECT count(*) FROM orders WHERE sale_id = $1 AND id::text = ANY($2)`, sale, suspects).Scan(&n)
	})
	return n, err
}

func countByStatus(results pgx.BatchResults, into map[string]int) error {
	rows, err := results.Query()
	if err != nil {
		return err
	}
	var (
		status string
		n      int
	)
	_, err = pgx.ForEachRow(rows, []any{&status, &n}, func() error { into[status] = n; return nil })
	return err
}

func (c check) read(results pgx.BatchResults) (Violation, error) {
	v := Violation{Invariant: c.invariant, Check: c.name}
	rows, err := results.Query()
	if err != nil {
		return v, err
	}
	var sample string
	_, err = pgx.ForEachRow(rows, []any{&sample, &v.Count}, func() error {
		if len(v.Samples) < maxSamples {
			v.Samples = append(v.Samples, sample)
		}
		return nil
	})
	return v, err
}
