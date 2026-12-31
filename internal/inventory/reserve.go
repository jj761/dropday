package inventory

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/orders"
	"dropday/internal/sales"

	"github.com/jackc/pgx/v5"
)

// maxClaimRetries is how often to try again when units look free but none could be claimed.
const maxClaimRetries = 3

// Recorder ties extra work to the transaction that decides the answer. The API uses it to store the
// idempotency record together with the reservation, so that both exist or neither does.
type Recorder interface {
	Before(ctx context.Context, tx pgx.Tx) error
	After(ctx context.Context, tx pgx.Tx, result Result) error
}

// NoRecorder does no extra work.
type NoRecorder struct{}

// Before does nothing.
func (NoRecorder) Before(context.Context, pgx.Tx) error { return nil }

// After does nothing.
func (NoRecorder) After(context.Context, pgx.Tx, Result) error { return nil }

// Reserve tries to give the user one unit.
func Reserve(ctx context.Context, d *db.DB, s Strategy, sale sales.Sale, userID string, rec Recorder) (Result, error) {
	for attempt := 0; ; attempt++ {
		result, err := claimOnce(ctx, d, s, sale, userID, rec)
		if err == nil {
			return result, nil
		}
		canRetry := attempt < maxClaimRetries

		switch {
		case errors.Is(err, orders.ErrAlreadyLive):
			result, err = existingOrder(ctx, d, sale, userID, rec)
			// The order may have ended between the two transactions. Then the user is free to try again.
			if errors.Is(err, orders.ErrNotFound) && canRetry {
				continue
			}
			return result, err

		case errors.Is(err, errNothingClaimed) && bugs.Enabled(bugs.SoldOutOnSkip):
			return recordOutcome(ctx, d, s, sale, SoldOut, rec)

		case errors.Is(err, errNothingClaimed):
			// SKIP LOCKED also skips a unit whose holder is about to roll back, so finding nothing does
			// not prove that nothing is free. Only this read of committed data can, and it is the moment
			// at which a sold-out answer is true.
			var c Counts
			if err := d.WithConn(ctx, func(q db.Querier) (err error) {
				c, err = s.counts(ctx, q, sale)
				return err
			}); err != nil {
				return Result{}, err
			}
			if c.Available > 0 && canRetry {
				if err := pause(ctx); err != nil {
					return Result{}, err
				}
				continue
			}
			return recordOutcome(ctx, d, s, sale, interpret(c), rec)

		default:
			return Result{}, err
		}
	}
}

// interpret decides what to tell a buyer who got nothing. Sold out is final, so it needs proof that
// no unit is free and none is merely held.
func interpret(c Counts) Outcome {
	if c.Available <= 0 && c.Reserved == 0 {
		return SoldOut
	}
	return Unavailable
}

func claimOnce(ctx context.Context, d *db.DB, s Strategy, sale sales.Sale, userID string, rec Recorder) (Result, error) {
	var result Result
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		if err := rec.Before(ctx, tx); err != nil {
			return err
		}
		order, err := s.claim(ctx, tx, sale, userID)
		if err != nil {
			return err
		}
		result = Result{Outcome: Reserved, Order: order}
		return rec.After(ctx, tx, result)
	})
	return result, err
}

func existingOrder(ctx context.Context, d *db.DB, sale sales.Sale, userID string, rec Recorder) (Result, error) {
	var result Result
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		// Look for the idempotency record again: the existing order may come from the very same
		// request, sent twice, and then the answer has to be the original one.
		if err := rec.Before(ctx, tx); err != nil {
			return err
		}
		order, err := orders.FindLive(ctx, tx, sale.ID, userID)
		if err != nil {
			return err
		}
		result = Result{Outcome: AlreadyHave, Order: order}
		return rec.After(ctx, tx, result)
	})
	return result, err
}

func recordOutcome(ctx context.Context, d *db.DB, s Strategy, sale sales.Sale, outcome Outcome, rec Recorder) (Result, error) {
	result := Result{Outcome: outcome}
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		if err := rec.Before(ctx, tx); err != nil {
			return err
		}
		if outcome == SoldOut && s.finalSoldOut() {
			if err := sales.MarkFinalSoldOut(ctx, tx, sale.ID); err != nil {
				return err
			}
		}
		return rec.After(ctx, tx, result)
	})
	return result, err
}

func pause(ctx context.Context) error {
	wait := time.Duration(5+rand.IntN(16)) * time.Millisecond // #nosec G404 -- only jitter
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}
