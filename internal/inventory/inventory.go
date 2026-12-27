// Package inventory hands out units. It has three interchangeable strategies, so that the same crowd
// can be run against a wrong one, a slow one and the final design.
package inventory

import (
	"context"
	"errors"
	"fmt"

	"dropday/internal/db"
	"dropday/internal/orders"
	"dropday/internal/sales"

	"github.com/jackc/pgx/v5"
)

// Outcome is the answer to a reserve attempt.
type Outcome string

// Every outcome.
const (
	Reserved    Outcome = "reserved"
	AlreadyHave Outcome = "already_have"
	SoldOut     Outcome = "sold_out"    // final: no unit will ever come back
	Unavailable Outcome = "unavailable" // nothing free right now, but a hold may still end
)

// Result is an outcome and, when the user holds a unit, their order.
type Result struct {
	Outcome Outcome
	Order   orders.Order
}

// errNothingClaimed means the strategy found no free unit. That alone does not prove there is none.
var errNothingClaimed = errors.New("no unit claimed")

// ErrBrokenInvariant means the stored state contradicts itself. It must never be ignored.
var ErrBrokenInvariant = errors.New("inventory invariant broken")

// Counts is how many units are free and how many are held but not sold.
type Counts struct {
	Available int
	Reserved  int
}

// Strategy is one way of giving out units. Every method runs inside the caller's transaction.
type Strategy interface {
	// claim creates the order and gives it a unit. It returns orders.ErrAlreadyLive or
	// errNothingClaimed when it cannot, and the transaction must then be rolled back.
	claim(ctx context.Context, tx pgx.Tx, sale sales.Sale, userID string) (orders.Order, error)
	// counts reads the committed stock, to decide what "nothing claimed" means.
	counts(ctx context.Context, q db.Querier, sale sales.Sale) (Counts, error)
	// finalSoldOut reports whether a sold-out answer may be remembered for the rest of the sale.
	finalSoldOut() bool

	// Release puts the order's unit back on sale. The order row must already be locked.
	Release(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error
	// MarkSold turns the order's unit into a sold one. The order row must already be locked.
	MarkSold(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error
}

// Options tune the strategies for experiments.
type Options struct {
	// FixedOffset makes unit_rows always search from the first unit instead of a random one.
	FixedOffset bool
}

// For returns the strategy with the given name.
func For(name string, opts Options) (Strategy, error) {
	switch name {
	case sales.Naive:
		return naive{}, nil
	case sales.SingleRow:
		return singleRow{}, nil
	case sales.UnitRows:
		return unitRows{randomOffset: !opts.FixedOffset}, nil
	default:
		return nil, fmt.Errorf("unknown strategy %q", name)
	}
}

// Apply moves a locked order to its next status and changes its unit to match. The caller must carry
// out the effects that are not about units: the email, the refund and the unresolved mark.
func Apply(ctx context.Context, tx pgx.Tx, s Strategy, sale sales.Sale, order orders.Order, event orders.Event) (orders.Status, orders.Effects, error) {
	to, effects, err := orders.Transition(order.Status, event)
	if err != nil {
		return order.Status, orders.Effects{}, err
	}
	if effects.ReleaseUnit {
		err = s.Release(ctx, tx, sale, order)
	} else if effects.SellUnit {
		err = s.MarkSold(ctx, tx, sale, order)
	}
	if err != nil {
		return order.Status, orders.Effects{}, err
	}
	return to, effects, orders.SetStatus(ctx, tx, order.ID, to)
}

func unitOf(order orders.Order) (int, error) {
	if order.UnitID == nil {
		return 0, fmt.Errorf("%w: order %s holds no unit", ErrBrokenInvariant, order.ID)
	}
	return *order.UnitID, nil
}

// releaseOwned and sellOwned change a unit only if this order still holds it. Anything else means
// the data is already wrong, so they fail loudly instead of hiding it.
func releaseOwned(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	return changeOwned(ctx, tx, sale, order, `
		UPDATE units SET status = 'available', order_id = NULL
		WHERE sale_id = $1 AND id = $2 AND order_id = $3 AND status = 'reserved'`)
}

func sellOwned(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	return changeOwned(ctx, tx, sale, order, `
		UPDATE units SET status = 'sold'
		WHERE sale_id = $1 AND id = $2 AND order_id = $3 AND status = 'reserved'`)
}

func changeOwned(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order, sql string) error {
	unit, err := unitOf(order)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, sql, sale.ID, unit, order.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: unit %d is not reserved by order %s", ErrBrokenInvariant, unit, order.ID)
	}
	return nil
}

func countUnits(ctx context.Context, q db.Querier, sale sales.Sale) (Counts, error) {
	var c Counts
	err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'available'), count(*) FILTER (WHERE status = 'reserved')
		FROM units WHERE sale_id = $1`, sale.ID).Scan(&c.Available, &c.Reserved)
	return c, err
}
