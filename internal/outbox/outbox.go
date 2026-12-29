// Package outbox gets messages to other services without losing any. A message is stored in the same
// transaction as the change it is about, and a worker sends it afterwards. It may be sent more than
// once, so every receiver has to recognise a repeat.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"dropday/internal/backoff"
	"dropday/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Topics.
const (
	OrderPaid       = "order.paid"
	RefundRequested = "refund.requested"
)

const (
	relayBatch  = 100
	sendAtOnce  = 16
	sendTimeout = 5 * time.Second
	// While a message is being sent no other worker may pick it up. If we die, it becomes due again.
	lease = "1 minute"
)

// Message is one stored message.
type Message struct {
	ID       int64
	EventID  uuid.UUID
	Topic    string
	Payload  []byte
	Attempts int
}

// Sender passes a message on. It must be safe to call twice with the same message.
type Sender func(ctx context.Context, m Message) error

// Write stores a message. It is sent only if tx commits.
func Write(ctx context.Context, tx pgx.Tx, topic string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outbox (event_id, topic, payload) VALUES ($1, $2, $3)`, uuid.New(), topic, raw); err != nil {
		return fmt.Errorf("write outbox: %w", err)
	}
	return nil
}

// Relay sends the messages that are due, and returns how many got through.
func Relay(d *db.DB, senders map[string]Sender) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		sent := 0
		for {
			batch, err := claim(ctx, d)
			if err != nil {
				return sent, err
			}
			n, err := sendAll(ctx, d, senders, batch)
			sent += n
			if err != nil || len(batch) < relayBatch {
				return sent, err
			}
		}
	}
}

func claim(ctx context.Context, d *db.DB) ([]Message, error) {
	var batch []Message
	err := d.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, `
			UPDATE outbox SET attempts = attempts + 1, next_attempt_at = now() + $2::interval
			WHERE id IN (SELECT id FROM outbox WHERE processed_at IS NULL AND next_attempt_at <= now()
			             ORDER BY next_attempt_at LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING id, event_id, topic, payload, attempts`, relayBatch, lease)
		if err != nil {
			return err
		}
		batch, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
		return err
	})
	return batch, err
}

func sendAll(ctx context.Context, d *db.DB, senders map[string]Sender, batch []Message) (int, error) {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		sent  int
		errs  []error
		slots = make(chan struct{}, sendAtOnce)
	)
	for _, m := range batch {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			ok, err := sendOne(ctx, d, senders[m.Topic], m)
			mu.Lock()
			defer mu.Unlock()
			if ok {
				sent++
			}
			errs = append(errs, err)
		})
	}
	wg.Wait()
	return sent, errors.Join(errs...)
}

func sendOne(ctx context.Context, d *db.DB, send Sender, m Message) (bool, error) {
	err := fmt.Errorf("no sender for topic %q", m.Topic)
	if send != nil {
		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		err = send(sendCtx, m)
		cancel()
	}
	if err != nil {
		// Expected while the receiver is down, so this is not an error of the job.
		slog.Warn("message not sent, will try again", "topic", m.Topic, "event_id", m.EventID, "attempt", m.Attempts, "err", err)
		wait := backoff.Delay(m.Attempts, rand.Float64()) // #nosec G404 -- only jitter
		return false, d.WithConn(ctx, func(q db.Querier) error {
			_, err := q.Exec(ctx, `UPDATE outbox SET next_attempt_at = now() + $2::interval WHERE id = $1`, m.ID, wait)
			return err
		})
	}
	return true, d.WithConn(ctx, func(q db.Querier) error {
		_, err := q.Exec(ctx, `UPDATE outbox SET processed_at = now() WHERE id = $1`, m.ID)
		return err
	})
}
