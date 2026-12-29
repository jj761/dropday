package payments

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"dropday/internal/db"
	"dropday/internal/orders"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	reconcileBatch  = 100
	reconcileAtOnce = 32

	checkEvery       = 5 * time.Second  // while the buyer is waiting
	checkClosedEvery = 10 * time.Second // after the unit was given up
	// A create takes at most a few seconds. If the provider still does not know the payment after
	// this long, it never got our request.
	notFoundAfter = 30 * time.Second
	// A request that was held up somewhere could still arrive after we gave up. We watch for that a
	// little longer, so that such a charge would be refunded.
	watchAfter = 5 * time.Minute
)

type openPayment struct {
	OrderID  uuid.UUID
	IntentID *string
	// GiveUp is true once the buyer may no longer pay: the deadline has passed or the order has ended.
	GiveUp bool
}

// Reconcile asks the provider about every payment that has been without a result for too long.
// This is what makes lost answers, lost webhooks and dead replicas harmless.
func (s *Service) Reconcile(ctx context.Context) (int, error) {
	return inBatches(ctx, s.claimPayments, s.reconcile)
}

// claimPayments also sets the time of the next check, so a claim needs no lock while we wait for the
// provider, and nothing is lost if this worker dies.
func (s *Service) claimPayments(ctx context.Context) ([]openPayment, error) {
	return collect[openPayment](ctx, s.DB, `
		UPDATE payments p
		SET next_check_at = now() + CASE WHEN o.status = 'payment_pending' THEN $2::interval ELSE $3::interval END
		FROM orders o
		WHERE o.id = p.order_id AND p.order_id IN (
			SELECT order_id FROM payments WHERE status IN ('creating', 'processing', 'unknown') AND next_check_at <= now()
			ORDER BY next_check_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING p.order_id, p.intent_id, o.status <> 'payment_pending' OR o.payment_deadline < now()`,
		reconcileBatch, checkEvery, checkClosedEvery)
}

func (s *Service) reconcile(ctx context.Context, p openPayment) error {
	intent, err := s.Provider.find(ctx, p.OrderID)
	if err == nil && intent.Status == Processing && p.GiveUp {
		// Cancelling settles it: the answer is either "canceled" or the result that came first.
		intent, err = s.Provider.cancel(ctx, intent.ID)
	}
	switch {
	case err == nil:
		return s.Apply(ctx, p.OrderID, intent)
	case errors.Is(err, ErrUnknown):
		return s.neverCreated(ctx, p.OrderID)
	case p.GiveUp:
		slog.Warn("no answer at the payment deadline", "order", p.OrderID, "err", err)
		return s.giveUp(ctx, p.OrderID)
	default:
		slog.Warn("payment not checked, will try again", "order", p.OrderID, "err", err)
		return nil
	}
}

// neverCreated ends a payment that the provider has not heard of.
func (s *Service) neverCreated(ctx context.Context, orderID uuid.UUID) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		order, p, err := lock(ctx, tx, orderID)
		if err != nil || p.intentID != nil || p.age < notFoundAfter {
			return err
		}
		status := "unknown"
		if p.age > watchAfter {
			status = Failed
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET status = $2 WHERE order_id = $1`, orderID, status); err != nil {
			return err
		}
		if order.Status != orders.PaymentPending {
			return nil
		}
		_, err = s.move(ctx, tx, order, orders.PaymentDeclined)
		return err
	})
}

// giveUp puts the unit back on sale although nobody knows whether the buyer paid. If it turns out
// that they did, the money goes back to them.
func (s *Service) giveUp(ctx context.Context, orderID uuid.UUID) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		order, _, err := lock(ctx, tx, orderID)
		if err != nil || order.Status != orders.PaymentPending {
			return err
		}
		effects, err := s.move(ctx, tx, order, orders.PaymentUnreachable)
		if err != nil || !effects.MarkUnresolved {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET payment_unresolved = true WHERE id = $1`, orderID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE payments SET status = 'unknown', next_check_at = now() + $2::interval WHERE order_id = $1`,
			orderID, checkClosedEvery)
		return err
	})
}

type openRefund struct{ OrderID uuid.UUID }

// ReconcileRefunds asks about refunds whose webhook has not arrived.
func (s *Service) ReconcileRefunds(ctx context.Context) (int, error) {
	return inBatches(ctx, func(ctx context.Context) ([]openRefund, error) {
		return collect[openRefund](ctx, s.DB, `
			UPDATE refunds SET next_check_at = now() + $2::interval WHERE order_id IN (
				SELECT order_id FROM refunds WHERE status = 'requested' AND next_check_at <= now()
				ORDER BY next_check_at LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING order_id`, reconcileBatch, checkEvery)
	}, func(ctx context.Context, r openRefund) error {
		status, err := s.Provider.refundStatus(ctx, r.OrderID)
		if err != nil || status != Succeeded {
			// Not asked for yet, not finished yet, or no answer. The outbox keeps asking for it.
			return nil
		}
		return s.tx(ctx, func(tx pgx.Tx) error { return s.refunded(ctx, tx, r.OrderID) })
	})
}

func collect[T any](ctx context.Context, d *db.DB, sql string, args ...any) ([]T, error) {
	var out []T
	err := d.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[T])
		return err
	})
	return out, err
}

// inBatches claims and handles items until nothing is due. One failure does not stop the others.
func inBatches[T any](ctx context.Context, claim func(context.Context) ([]T, error), handle func(context.Context, T) error) (int, error) {
	done, slots := 0, make(chan struct{}, reconcileAtOnce)
	for {
		batch, err := claim(ctx)
		if err != nil {
			return done, err
		}
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, item := range batch {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				errs[i] = handle(ctx, item)
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err == nil {
				done++
			}
		}
		if err := errors.Join(errs...); err != nil || len(batch) < reconcileBatch {
			return done, err
		}
	}
}
