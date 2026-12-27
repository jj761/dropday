package orders

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dropday/internal/db"
	"dropday/internal/sales"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	// ErrNotFound means there is no such order.
	ErrNotFound = errors.New("order not found")
	// ErrAlreadyLive means the user already holds a live order in this sale.
	ErrAlreadyLive = errors.New("user already has a live order in this sale")
)

// Order is one buyer's claim on one unit.
type Order struct {
	ID              uuid.UUID
	SaleID          string
	UserID          string
	UnitID          *int // nil until a unit is claimed
	Status          Status
	AmountCents     int
	ReservedUntil   time.Time
	PaymentDeadline *time.Time
}

const columns = `id, sale_id, user_id, unit_id, status, amount_cents, reserved_until, payment_deadline`

func scan(row pgx.Row) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.SaleID, &o.UserID, &o.UnitID, &o.Status, &o.AmountCents, &o.ReservedUntil, &o.PaymentDeadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrNotFound
	}
	return o, err
}

// Insert creates a reserved order. The hold is timed by the database clock.
// If the user already has a live order it returns ErrAlreadyLive, and the transaction must be rolled back.
func Insert(ctx context.Context, tx pgx.Tx, sale sales.Sale, userID string, unitID *int) (Order, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Order{}, err
	}
	o, err := scan(tx.QueryRow(ctx, `
		INSERT INTO orders (id, sale_id, user_id, unit_id, status, amount_cents, reserved_until)
		VALUES ($1, $2, $3, $4, 'reserved', $5, now() + $6::interval)
		RETURNING `+columns, id, sale.ID, userID, unitID, sale.PriceCents, sale.ReservationTTL))
	if db.IsUniqueViolation(err, "orders_one_live_per_user") {
		return Order{}, ErrAlreadyLive
	}
	if err != nil {
		return Order{}, fmt.Errorf("insert order: %w", err)
	}
	return o, nil
}

// SetUnit links a claimed unit to its order.
func SetUnit(ctx context.Context, tx pgx.Tx, id uuid.UUID, unitID int) error {
	_, err := tx.Exec(ctx, `UPDATE orders SET unit_id = $2 WHERE id = $1`, id, unitID)
	return err
}

// Get reads an order.
func Get(ctx context.Context, q db.Querier, id uuid.UUID) (Order, error) {
	return scan(q.QueryRow(ctx, `SELECT `+columns+` FROM orders WHERE id = $1`, id))
}

// FindLive returns the user's live order in a sale, or ErrNotFound.
func FindLive(ctx context.Context, q db.Querier, saleID, userID string) (Order, error) {
	return scan(q.QueryRow(ctx, `SELECT `+columns+` FROM orders
		WHERE sale_id = $1 AND user_id = $2 AND status IN ('reserved', 'payment_pending', 'paid')`, saleID, userID))
}

// LockForUpdate reads an order and locks it until the transaction ends. Every transition starts here,
// so two things can never happen to the same order at once.
func LockForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Order, error) {
	return scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM orders WHERE id = $1 FOR UPDATE`, id))
}

// ClaimExpired locks up to limit orders whose hold has run out, skipping any that another worker
// or a buyer is already handling.
func ClaimExpired(ctx context.Context, tx pgx.Tx, limit int) ([]Order, error) {
	rows, err := tx.Query(ctx, `SELECT `+columns+` FROM orders
		WHERE status = 'reserved' AND reserved_until < now()
		ORDER BY reserved_until LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Order, error) { return scan(row) })
}

// SetStatus stores a new status. Use it only with the result of Transition on a locked order.
func SetStatus(ctx context.Context, tx pgx.Tx, id uuid.UUID, to Status) error {
	_, err := tx.Exec(ctx, `UPDATE orders SET status = $2, updated_at = now() WHERE id = $1`, id, to)
	return err
}
