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

// singleRow keeps one counter per sale. It is correct, but every buyer has to wait for the lock on
// that one row, so adding buyers or servers does not make it faster.
type singleRow struct{}

func (singleRow) claim(ctx context.Context, tx pgx.Tx, sale sales.Sale, userID string) (orders.Order, error) {
	// The check and the change are one statement, and it holds the row lock until the transaction ends.
	tag, err := tx.Exec(ctx, `UPDATE stock SET remaining = remaining - 1 WHERE sale_id = $1 AND remaining > 0`, sale.ID)
	if err != nil {
		return orders.Order{}, err
	}
	if tag.RowsAffected() == 0 {
		return orders.Order{}, errNothingClaimed
	}
	var unit int
	err = tx.QueryRow(ctx, `
		SELECT id FROM units WHERE sale_id = $1 AND status = 'available' ORDER BY id LIMIT 1 FOR UPDATE`, sale.ID).Scan(&unit)
	if errors.Is(err, pgx.ErrNoRows) {
		return orders.Order{}, fmt.Errorf("%w: the counter shows stock but no unit is free", ErrBrokenInvariant)
	}
	if err != nil {
		return orders.Order{}, err
	}
	order, err := orders.Insert(ctx, tx, sale, userID, &unit)
	if err != nil {
		return orders.Order{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE units SET status = 'reserved', order_id = $3 WHERE sale_id = $1 AND id = $2`,
		sale.ID, unit, order.ID)
	return order, err
}

func (singleRow) counts(ctx context.Context, q db.Querier, sale sales.Sale) (Counts, error) {
	var c Counts
	err := q.QueryRow(ctx, `
		SELECT remaining, (SELECT count(*) FROM units WHERE sale_id = $1 AND status = 'reserved')
		FROM stock WHERE sale_id = $1`, sale.ID).Scan(&c.Available, &c.Reserved)
	return c, err
}

func (singleRow) finalSoldOut() bool { return true }

// Release locks the counter before the unit, the same order as claim, so the two cannot deadlock.
func (singleRow) Release(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	if _, err := tx.Exec(ctx, `UPDATE stock SET remaining = remaining + 1 WHERE sale_id = $1`, sale.ID); err != nil {
		return err
	}
	return releaseOwned(ctx, tx, sale, order)
}

// MarkSold leaves the counter alone: it already went down when the unit was reserved.
func (singleRow) MarkSold(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	return sellOwned(ctx, tx, sale, order)
}
