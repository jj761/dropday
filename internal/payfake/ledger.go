// Package payfake is a pretend payment provider. It keeps its own ledger, works like the real ones,
// and can be told to fail in all the ways that real ones do.
package payfake

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"dropday/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Schema holds the migrations of the provider and of the mail service, which share one database.
var Schema fs.FS = migrations

// Statuses of an intent. A refund only uses the first two.
const (
	processing = "processing"
	succeeded  = "succeeded"
	failed     = "failed"
	canceled   = "canceled"
)

var (
	errNotFound   = errors.New("not_found")
	errKeyReused  = errors.New("idempotency_key_reused")
	errNotCharged = errors.New("intent_not_succeeded")
	errTooMuch    = errors.New("refund_exceeds_charge")
)

// Intent is one attempt to charge a buyer.
type Intent struct {
	ID       string `json:"id"`
	OrderID  string `json:"order_id"`
	Amount   int    `json:"amount"`
	Currency string `json:"currency"`
	Status   string `json:"status"`
	Seq      int    `json:"seq"`
}

// Refund gives a charge back.
type Refund struct {
	ID       string `json:"id"`
	IntentID string `json:"intent_id"`
	Amount   int    `json:"amount"`
	Status   string `json:"status"`
}

// event is the body of a webhook.
type event struct {
	EventID  uuid.UUID `json:"event_id"`
	Type     string    `json:"type"`
	IntentID string    `json:"intent_id"`
	OrderID  string    `json:"order_id"`
	Seq      int       `json:"seq"`
	Amount   int       `json:"amount"`
}

const (
	intentColumns = `id, order_id, amount, currency, status, event_seq`
	refundColumns = `id, intent_id, amount, status`
)

func scanIntent(row pgx.Row) (Intent, error) {
	var i Intent
	err := row.Scan(&i.ID, &i.OrderID, &i.Amount, &i.Currency, &i.Status, &i.Seq)
	return i, orNotFound(err)
}

func scanRefund(row pgx.Row) (Refund, error) {
	var r Refund
	err := row.Scan(&r.ID, &r.IntentID, &r.Amount, &r.Status)
	return r, orNotFound(err)
}

func orNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	return err
}

func (s *Server) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return s.db.WithTx(ctx, pgx.ReadCommitted, fn)
}

// createIntent starts a charge, or returns the one that this key already started.
func (s *Server) createIntent(ctx context.Context, key string, want Intent, loseAnswer bool) (Intent, error) {
	var got Intent
	delay := s.chance.pick(func(s Settings) Range { return s.ProcessingDelayMS })
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		if _, err = tx.Exec(ctx, `
			INSERT INTO intents (id, idempotency_key, order_id, amount, currency, status, finalize_at)
			VALUES ($1, $2, $3, $4, $5, 'processing', now() + $6::interval) ON CONFLICT (idempotency_key) DO NOTHING`,
			"pi_"+uuid.NewString(), key, want.OrderID, want.Amount, want.Currency, delay); err != nil {
			return err
		}
		got, err = scanIntent(tx.QueryRow(ctx, `
			UPDATE intents SET answer_lost = answer_lost OR $2 WHERE idempotency_key = $1 RETURNING `+intentColumns, key, loseAnswer))
		return err
	})
	if err == nil && (got.OrderID != want.OrderID || got.Amount != want.Amount || got.Currency != want.Currency) {
		return Intent{}, errKeyReused
	}
	return got, err
}

// cancelIntent stops a charge that has no result yet. An intent that already has one is returned
// unchanged. The row lock makes sure that a cancelled intent can never succeed.
func (s *Server) cancelIntent(ctx context.Context, id string) (Intent, error) {
	var got Intent
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		got, err = scanIntent(tx.QueryRow(ctx, `SELECT `+intentColumns+` FROM intents WHERE id = $1 FOR UPDATE`, id))
		if err != nil || got.Status != processing {
			return err
		}
		got, err = s.finish(ctx, tx, got.ID, canceled)
		return err
	})
	return got, err
}

// finish gives a locked, processing intent its result and announces it.
func (s *Server) finish(ctx context.Context, tx pgx.Tx, id, status string) (Intent, error) {
	i, err := scanIntent(tx.QueryRow(ctx, `
		UPDATE intents SET status = $2, event_seq = event_seq + 1, finalized_at = now()
		WHERE id = $1 RETURNING `+intentColumns, id, status))
	if err != nil {
		return i, err
	}
	return i, s.announce(ctx, tx, event{Type: "payment_intent." + status, IntentID: i.ID, OrderID: i.OrderID, Seq: i.Seq, Amount: i.Amount})
}

// createRefund gives money back, but never more than was taken.
func (s *Server) createRefund(ctx context.Context, key, intentID string, amount int) (Refund, error) {
	var got Refund
	delay := s.chance.pick(func(s Settings) Range { return s.RefundDelayMS })
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// The lock makes refunds of one intent take turns, so two cannot both fit in what is left.
		intent, err := scanIntent(tx.QueryRow(ctx, `SELECT `+intentColumns+` FROM intents WHERE id = $1 FOR UPDATE`, intentID))
		if err != nil {
			return err
		}
		got, err = scanRefund(tx.QueryRow(ctx, `SELECT `+refundColumns+` FROM refunds WHERE idempotency_key = $1`, key))
		if err == nil {
			if got.IntentID != intentID || got.Amount != amount {
				return errKeyReused
			}
			return nil
		}
		if !errors.Is(err, errNotFound) {
			return err
		}
		if intent.Status != succeeded {
			return errNotCharged
		}
		var already int
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM refunds WHERE intent_id = $1`, intentID).Scan(&already); err != nil {
			return err
		}
		if already+amount > intent.Amount {
			return errTooMuch
		}
		got, err = scanRefund(tx.QueryRow(ctx, `
			INSERT INTO refunds (id, idempotency_key, intent_id, amount, status, finalize_at)
			VALUES ($1, $2, $3, $4, 'processing', now() + $5::interval) RETURNING `+refundColumns,
			"re_"+uuid.NewString(), key, intentID, amount, delay))
		if db.IsUniqueViolation(err, "refunds_idempotency_key_key") {
			return errKeyReused // the same key, at the same time, for another intent
		}
		return err
	})
	return got, err
}

const finalizeBatch = 200

// Finalize gives a result to every charge and refund whose time has come, and returns how many.
func (s *Server) Finalize(ctx context.Context) (int, error) {
	total := 0
	for _, batch := range []func(context.Context, pgx.Tx) (int, error){s.finalizeIntents, s.finalizeRefunds} {
		for {
			n := 0
			if err := s.tx(ctx, func(tx pgx.Tx) (err error) { n, err = batch(ctx, tx); return err }); err != nil {
				return total, err
			}
			total += n
			if n < finalizeBatch {
				break
			}
		}
	}
	return total, nil
}

func (s *Server) finalizeIntents(ctx context.Context, tx pgx.Tx) (int, error) {
	ids, err := due(ctx, tx, "intents")
	for _, id := range ids {
		status := succeeded
		if s.chance.declined() {
			status = failed
		}
		if _, err := s.finish(ctx, tx, id, status); err != nil {
			return 0, err
		}
	}
	return len(ids), err
}

func (s *Server) finalizeRefunds(ctx context.Context, tx pgx.Tx) (int, error) {
	ids, err := due(ctx, tx, "refunds")
	for _, id := range ids {
		e := event{Type: "refund.succeeded"}
		if err := tx.QueryRow(ctx, `
			WITH r AS (UPDATE refunds SET status = 'succeeded' WHERE id = $1 RETURNING intent_id, amount)
			UPDATE intents i SET event_seq = event_seq + 1 FROM r WHERE i.id = r.intent_id
			RETURNING i.id, i.order_id, i.event_seq, r.amount`, id).Scan(&e.IntentID, &e.OrderID, &e.Seq, &e.Amount); err != nil {
			return 0, err
		}
		if err := s.announce(ctx, tx, e); err != nil {
			return 0, err
		}
	}
	return len(ids), err
}

func due(ctx context.Context, tx pgx.Tx, table string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM `+table+` WHERE status = 'processing' AND finalize_at <= now()
		ORDER BY finalize_at LIMIT $1 FOR UPDATE SKIP LOCKED`, finalizeBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// announce queues the webhook for an event, in the same transaction as the event itself.
func (s *Server) announce(ctx context.Context, tx pgx.Tx, e event) error {
	e.EventID = uuid.New()
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	deliveries := 1
	dropped := s.chance.happens(faultDrop, func(s Settings) float64 { return s.WebhookDrop })
	if !dropped && s.chance.happens(faultDuplicate, func(s Settings) float64 { return s.WebhookDuplicate }) {
		deliveries = 2
	}
	for range deliveries {
		delay := time.Duration(0)
		if !dropped {
			delay = s.chance.pick(func(s Settings) Range { return s.WebhookDelayMS })
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO pending_webhooks (event_id, order_id, body, deliver_at, dropped)
			VALUES ($1, $2, $3, now() + $4::interval, $5)`, e.EventID, e.OrderID, body, delay, dropped); err != nil {
			return err
		}
	}
	return nil
}
