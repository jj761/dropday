package payfake

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"dropday/internal/backoff"
	"dropday/internal/db"
	"dropday/internal/signature"

	"github.com/jackc/pgx/v5"
)

const (
	deliverBatch   = 200
	deliverAtOnce  = 32
	deliverTimeout = 5 * time.Second
	// While a delivery is being tried nobody else may pick it up. If we die, it becomes due again.
	deliverLease = "1 minute"
)

type delivery struct {
	ID       int64
	Body     []byte
	Attempts int
}

// Deliver sends every webhook that is due and returns how many it tried. One that is not accepted
// is tried again later, for as long as it takes.
func (s *Server) Deliver(ctx context.Context) (int, error) {
	total := 0
	for {
		batch, err := s.claimWebhooks(ctx)
		if err != nil {
			return total, err
		}
		var (
			wg    sync.WaitGroup
			slots = make(chan struct{}, deliverAtOnce)
		)
		for _, d := range batch {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				if err := s.deliverOne(ctx, d); err != nil && ctx.Err() == nil {
					slog.Warn("webhook not recorded", "id", d.ID, "err", err)
				}
			})
		}
		wg.Wait()
		total += len(batch)
		if len(batch) < deliverBatch {
			return total, nil
		}
	}
}

func (s *Server) claimWebhooks(ctx context.Context) ([]delivery, error) {
	var batch []delivery
	err := s.db.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, `
			UPDATE pending_webhooks SET attempts = attempts + 1, deliver_at = now() + $2::interval
			WHERE id IN (SELECT id FROM pending_webhooks WHERE delivered_at IS NULL AND NOT dropped AND deliver_at <= now()
			             ORDER BY deliver_at LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING id, body, attempts`, deliverBatch, deliverLease)
		if err != nil {
			return err
		}
		batch, err = pgx.CollectRows(rows, pgx.RowToStructByPos[delivery])
		return err
	})
	return batch, err
}

func (s *Server) deliverOne(ctx context.Context, d delivery) error {
	sent := s.send(ctx, d.Body)
	if sent != nil {
		slog.Debug("webhook not accepted", "id", d.ID, "attempt", d.Attempts, "err", sent)
	}
	return s.db.WithConn(ctx, func(q db.Querier) error {
		if sent == nil {
			_, err := q.Exec(ctx, `UPDATE pending_webhooks SET delivered_at = now() WHERE id = $1`, d.ID)
			return err
		}
		wait := backoff.Delay(d.Attempts-1, rand.Float64()) // #nosec G404 -- only jitter
		_, err := q.Exec(ctx, `UPDATE pending_webhooks SET deliver_at = now() + $2::interval WHERE id = $1`, d.ID, wait)
		return err
	})
}

func (s *Server) send(ctx context.Context, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(signature.Header, signature.Sign(s.cfg.WebhookKey, body, time.Now()))
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10)) // so that the connection can be used again
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
