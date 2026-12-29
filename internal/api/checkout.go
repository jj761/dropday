package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"dropday/internal/idempotency"
	"dropday/internal/orders"
	"dropday/internal/payments"
	"dropday/internal/signature"

	"github.com/jackc/pgx/v5"
)

func (s *Server) checkout(w http.ResponseWriter, r *http.Request) error {
	userID, err := s.user(r)
	if err != nil {
		return err
	}
	id, err := orderID(r)
	if err != nil {
		return err
	}
	req, err := idempotentRequest(r, userID)
	if err != nil {
		return err
	}
	ctx, cancel := operation(r)
	defer cancel()

	var (
		order   orders.Order
		outcome payments.Outcome
		body    = []byte(`{"status":"` + orders.PaymentPending + `"}`)
	)
	err = idempotency.Run(func() error {
		return s.cfg.DB.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
			var err error
			// The lock comes before the look at the key. Of two copies sent at once, the second then
			// waits for the first and finds its answer.
			if order, err = orders.LockForUpdate(ctx, tx, id); err != nil {
				return err
			}
			if err := ownOrder(order, userID); err != nil {
				return err
			}
			if err := idempotency.Lookup(ctx, tx, req); err != nil {
				return err
			}
			if outcome, err = s.cfg.Payments.Begin(ctx, tx, order); err != nil || outcome != payments.Started {
				return err
			}
			return idempotency.Store(ctx, tx, req, http.StatusAccepted, body)
		})
	})
	if err != nil {
		return answer(w, 0, nil, err)
	}
	switch outcome {
	case payments.Started:
		s.startPayment(order)
		writeRaw(w, http.StatusAccepted, body)
	case payments.Underway:
		writeJSON(w, http.StatusOK, map[string]any{"status": order.Status})
	case payments.TooLate:
		return fail(http.StatusGone, "expired")
	default:
		return fail(http.StatusConflict, "invalid_state").with("status", order.Status)
	}
	return nil
}

// startPayment contacts the provider without making the buyer wait. If this replica dies now, the
// reconciler finds the order.
func (s *Server) startPayment(order orders.Order) {
	s.background.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
		defer cancel()
		if err := s.cfg.Payments.Start(ctx, order); err != nil {
			slog.Warn("payment not started, the reconciler takes over", "order", order.ID, "err", err)
		}
	})
}

// Wait returns once the work that was still going on after the answers has finished.
func (s *Server) Wait() { s.background.Wait() }

func (s *Server) paymentWebhook(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r)
	if err != nil {
		return err
	}
	if err := signature.Verify(s.cfg.WebhookKey, body, r.Header.Get(signature.Header), time.Now()); err != nil {
		return fail(http.StatusBadRequest, "invalid_signature")
	}
	var e payments.Event
	if err := json.Unmarshal(body, &e); err != nil || !e.Valid() {
		return fail(http.StatusBadRequest, "invalid_event")
	}
	ctx, cancel := operation(r)
	defer cancel()
	if err := s.cfg.Payments.Receive(ctx, e); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			slog.Warn("webhook not applied", "event_id", e.ID, "order", e.OrderID, "err", err)
		}
		return fail(http.StatusServiceUnavailable, "try_again") // the provider sends it again later
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	return nil
}
