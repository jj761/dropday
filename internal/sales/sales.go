// Package sales holds the sale type and its storage.
package sales

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"dropday/internal/db"

	"github.com/jackc/pgx/v5"
)

// The three inventory strategies a sale can use.
const (
	Naive     = "naive"
	SingleRow = "single_row"
	UnitRows  = "unit_rows"
)

var (
	// ErrNotFound means there is no sale with that id.
	ErrNotFound = errors.New("sale not found")
	// ErrExists means a sale with that id was already created.
	ErrExists = errors.New("sale already exists")
	// ErrInvalid wraps every validation failure.
	ErrInvalid = errors.New("invalid sale")
)

// Sale is one flash sale.
type Sale struct {
	ID             string
	Name           string
	TotalUnits     int
	PriceCents     int
	Currency       string
	Strategy       string
	PerUserLimit   int
	StartsAt       time.Time
	ReservationTTL time.Duration
	PaymentWindow  time.Duration
	FinalSoldOut   bool
	// StartsIn is how far away the start was, by the database clock, when the sale was read.
	StartsIn time.Duration
}

// New describes a sale to create. Set StartsAt, or leave it zero to start StartsIn from now.
type New struct {
	ID             string
	Name           string
	TotalUnits     int
	PriceCents     int
	Strategy       string
	PerUserLimit   int
	StartsAt       time.Time
	StartsIn       time.Duration
	ReservationTTL time.Duration
	PaymentWindow  time.Duration
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (n *New) validate() error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }
	switch {
	case !idPattern.MatchString(n.ID):
		return bad("id must be 1 to 63 lowercase letters, digits, '-' or '_'")
	case n.Name == "":
		return bad("name is required")
	case n.TotalUnits <= 0 || n.TotalUnits > 1_000_000:
		return bad("total_units must be between 1 and 1000000")
	case n.PriceCents <= 0:
		return bad("price_cents must be positive")
	case n.Strategy != Naive && n.Strategy != SingleRow && n.Strategy != UnitRows:
		return bad("strategy must be naive, single_row or unit_rows")
	case n.PerUserLimit != 1:
		// The limit is enforced by a unique index that can only express "one".
		return bad("per_user_limit must be 1")
	case n.ReservationTTL <= 0 || n.PaymentWindow <= 0:
		return bad("reservation_ttl and payment_window must be positive")
	}
	return nil
}

// Create stores the sale, its units and its stock counter in the caller's transaction.
func Create(ctx context.Context, tx pgx.Tx, n New) error {
	if err := n.validate(); err != nil {
		return err
	}
	var startsAt *time.Time
	if !n.StartsAt.IsZero() {
		startsAt = &n.StartsAt
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO sales (id, name, total_units, price_cents, strategy, per_user_limit, starts_at, reservation_ttl, payment_window)
		VALUES ($1, $2, $3, $4, $5, $6, coalesce($7, now() + $8::interval), $9, $10)`,
		n.ID, n.Name, n.TotalUnits, n.PriceCents, n.Strategy, n.PerUserLimit, startsAt, n.StartsIn, n.ReservationTTL, n.PaymentWindow)
	if db.IsUniqueViolation(err, "sales_pkey") {
		return ErrExists
	}
	if err != nil {
		return fmt.Errorf("insert sale: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO units (sale_id, id, status) SELECT $1, g, 'available' FROM generate_series(1, $2::int) g`,
		n.ID, n.TotalUnits); err != nil {
		return fmt.Errorf("insert units: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO stock (sale_id, remaining) VALUES ($1, $2)`, n.ID, n.TotalUnits); err != nil {
		return fmt.Errorf("insert stock: %w", err)
	}
	return nil
}

// Get reads one sale.
func Get(ctx context.Context, q db.Querier, id string) (Sale, error) {
	var s Sale
	err := q.QueryRow(ctx, `
		SELECT id, name, total_units, price_cents, currency, strategy, per_user_limit, starts_at,
		       reservation_ttl, payment_window, final_sold_out,
		       extract(epoch FROM starts_at - now())::float8 * interval '1 second'
		FROM sales WHERE id = $1`, id).
		Scan(&s.ID, &s.Name, &s.TotalUnits, &s.PriceCents, &s.Currency, &s.Strategy, &s.PerUserLimit, &s.StartsAt,
			&s.ReservationTTL, &s.PaymentWindow, &s.FinalSoldOut, &s.StartsIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return Sale{}, ErrNotFound
	}
	if err != nil {
		return Sale{}, fmt.Errorf("read sale: %w", err)
	}
	return s, nil
}

// MarkFinalSoldOut records that every unit is sold. Sold units never come back, so this is never undone.
func MarkFinalSoldOut(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE sales SET final_sold_out = true WHERE id = $1 AND NOT final_sold_out`, id)
	return err
}

// Delete removes a sale and everything that belongs to it.
func Delete(ctx context.Context, tx pgx.Tx, id string) error {
	for _, sql := range []string{
		// Background jobs may still be working on the sale. Every change to an order, and every new payment or
		// refund for it, has to wait for these locks, and then finds nothing left to change.
		`SELECT 1 FROM sales WHERE id = $1 FOR UPDATE`,
		`SELECT 1 FROM orders WHERE sale_id = $1 ORDER BY id FOR UPDATE`,
		`DELETE FROM idempotency_keys k USING orders o WHERE o.sale_id = $1 AND k.endpoint = 'POST /orders/' || o.id || '/checkout'`,
		`DELETE FROM outbox m USING orders o WHERE o.sale_id = $1 AND m.payload->>'order_id' = o.id::text`,
		`DELETE FROM webhook_events e USING payments p, orders o WHERE e.intent_id = p.intent_id AND p.order_id = o.id AND o.sale_id = $1`,
		`DELETE FROM payments p USING orders o WHERE p.order_id = o.id AND o.sale_id = $1`,
		`DELETE FROM refunds r USING orders o WHERE r.order_id = o.id AND o.sale_id = $1`,
		`DELETE FROM orders WHERE sale_id = $1`,
		`DELETE FROM units WHERE sale_id = $1`,
		`DELETE FROM stock WHERE sale_id = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			return fmt.Errorf("delete sale data: %w", err)
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM sales WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete sale: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
