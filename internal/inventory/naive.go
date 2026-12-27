package inventory

// THIS STRATEGY IS WRONG ON PURPOSE. It is the "before" picture: code that looks reasonable, passes a
// test with one buyer, and sells the same unit to several people as soon as two arrive together.
// It exists only so that the other strategies have something to be compared with. Do not fix it.

import (
	"context"
	"errors"

	"dropday/internal/db"
	"dropday/internal/orders"
	"dropday/internal/sales"

	"github.com/jackc/pgx/v5"
)

type naive struct{}

func (naive) claim(ctx context.Context, tx pgx.Tx, sale sales.Sale, userID string) (orders.Order, error) {
	// Mistake 1: read without a lock. Another buyer can read the same values right now.
	var remaining int
	if err := tx.QueryRow(ctx, `SELECT remaining FROM stock WHERE sale_id = $1`, sale.ID).Scan(&remaining); err != nil {
		return orders.Order{}, err
	}
	if remaining <= 0 {
		return orders.Order{}, errNothingClaimed
	}
	var unit int
	err := tx.QueryRow(ctx, `SELECT id FROM units WHERE sale_id = $1 AND status = 'available' ORDER BY id LIMIT 1`, sale.ID).Scan(&unit)
	if errors.Is(err, pgx.ErrNoRows) {
		return orders.Order{}, errNothingClaimed
	}
	if err != nil {
		return orders.Order{}, err
	}
	order, err := orders.Insert(ctx, tx, sale, userID, &unit)
	if err != nil {
		return orders.Order{}, err
	}
	// Mistake 2: take the unit without checking that it is still free. The last writer wins the row,
	// but every writer keeps an order for it.
	if _, err := tx.Exec(ctx, `UPDATE units SET status = 'reserved', order_id = $3 WHERE sale_id = $1 AND id = $2`,
		sale.ID, unit, order.ID); err != nil {
		return orders.Order{}, err
	}
	// Mistake 3: write back a number computed from the old read, losing everyone else's update.
	_, err = tx.Exec(ctx, `UPDATE stock SET remaining = $2 WHERE sale_id = $1`, sale.ID, remaining-1)
	return order, err
}

// counts trusts the counter when it says "empty", as naive code would.
func (naive) counts(ctx context.Context, q db.Querier, sale sales.Sale) (Counts, error) {
	var remaining int
	if err := q.QueryRow(ctx, `SELECT remaining FROM stock WHERE sale_id = $1`, sale.ID).Scan(&remaining); err != nil {
		return Counts{}, err
	}
	if remaining <= 0 {
		return Counts{}, nil
	}
	return countUnits(ctx, q, sale)
}

// finalSoldOut is false so that the naive counter can never switch on the shared early "no".
func (naive) finalSoldOut() bool { return false }

// Release does not check who holds the unit, so it can free one that someone else has.
func (naive) Release(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	unit, err := unitOf(order)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE units SET status = 'available', order_id = NULL WHERE sale_id = $1 AND id = $2`, sale.ID, unit); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE stock SET remaining = remaining + 1 WHERE sale_id = $1`, sale.ID)
	return err
}

// MarkSold does not check who holds the unit either, so two buyers can both pay for it.
func (naive) MarkSold(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	unit, err := unitOf(order)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE units SET status = 'sold' WHERE sale_id = $1 AND id = $2`, sale.ID, unit)
	return err
}
