package inventory

import (
	"context"
	"errors"
	"math/rand/v2"

	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/orders"
	"dropday/internal/sales"

	"github.com/jackc/pgx/v5"
)

// unitRows is the final design. Every unit is its own row, and a buyer skips rows that somebody else
// is holding instead of waiting for them. Two buyers can never claim the same row, and they rarely
// meet at all because each starts searching at a random unit.
type unitRows struct {
	randomOffset bool
}

func (u unitRows) claim(ctx context.Context, tx pgx.Tx, sale sales.Sale, userID string) (orders.Order, error) {
	// The order goes first. If the user already has one, we find out before touching any unit.
	order, err := orders.Insert(ctx, tx, sale, userID, nil)
	if err != nil {
		return orders.Order{}, err
	}
	start := 1
	if u.randomOffset {
		start = rand.IntN(sale.TotalUnits) + 1 // #nosec G404 -- only spreads load, nothing secret
	}
	unit, err := claimFrom(ctx, tx, sale, order, start)
	if errors.Is(err, errNothingClaimed) && start > 1 {
		// Nothing free from here to the end, so wrap around and search from the beginning.
		unit, err = claimFrom(ctx, tx, sale, order, 1)
	}
	if err != nil {
		return orders.Order{}, err
	}
	order.UnitID = &unit
	return order, nil
}

// claimFrom takes the first free unit from start onwards and links it to the order. Both changes are
// one statement, because every trip to the database keeps a connection from the next buyer.
func claimFrom(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order, start int) (int, error) {
	if bugs.Enabled(bugs.NoStatusCheck) {
		return claimUnchecked(ctx, tx, sale, order, start)
	}
	var unit int
	err := tx.QueryRow(ctx, `
		WITH pick AS (
			SELECT sale_id, id FROM units
			WHERE sale_id = $1 AND status = 'available' AND id >= $2
			ORDER BY id LIMIT 1
			FOR UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE units u SET status = 'reserved', order_id = $3
			FROM pick WHERE u.sale_id = pick.sale_id AND u.id = pick.id
			RETURNING u.id
		)
		UPDATE orders o SET unit_id = claimed.id FROM claimed WHERE o.id = $3
		RETURNING o.unit_id`, sale.ID, start, order.ID).Scan(&unit)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errNothingClaimed
	}
	return unit, err
}

// claimUnchecked is a planted bug: between the look and the update, somebody else can take the unit.
func claimUnchecked(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order, start int) (int, error) {
	var unit int
	err := tx.QueryRow(ctx, `SELECT id FROM units WHERE sale_id = $1 AND status = 'available' AND id >= $2 ORDER BY id LIMIT 1`, sale.ID, start).Scan(&unit)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errNothingClaimed
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `
		WITH claimed AS (UPDATE units SET status = 'reserved', order_id = $3 WHERE sale_id = $1 AND id = $2 RETURNING id)
		UPDATE orders SET unit_id = claimed.id FROM claimed WHERE orders.id = $3`, sale.ID, unit, order.ID)
	return unit, err
}

func (unitRows) counts(ctx context.Context, q db.Querier, sale sales.Sale) (Counts, error) {
	return countUnits(ctx, q, sale)
}

func (unitRows) finalSoldOut() bool { return true }

func (unitRows) Release(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	return releaseOwned(ctx, tx, sale, order)
}

func (unitRows) MarkSold(ctx context.Context, tx pgx.Tx, sale sales.Sale, order orders.Order) error {
	return sellOwned(ctx, tx, sale, order)
}
