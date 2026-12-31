// Package jobs holds the background work. There is no leader: every job claims its work with locks
// that others skip, so any number of workers can run and any of them can be killed.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/idempotency"
	"dropday/internal/inventory"
	"dropday/internal/orders"
	"dropday/internal/sales"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
)

const (
	sweepBatch     = 500
	keyLife        = 24 * time.Hour
	jobRunDeadline = 30 * time.Second
)

var (
	itemsDone = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dd_job_items_total", Help: "Items a background job finished.",
	}, []string{"job"})
	jobErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dd_job_errors_total", Help: "Runs of a background job that failed.",
	}, []string{"job"})
	jobLag = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dd_job_lag_seconds", Help: "Age of the oldest item that is due but not done.",
	}, []string{"job"})
)

// Job does one round of work and returns how many items it finished.
type Job func(ctx context.Context) (int, error)

// Loop runs a job again and again until ctx ends. A failed round is logged and tried again later.
func Loop(ctx context.Context, name string, every time.Duration, job Job) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		runOnce(ctx, name, job)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runOnce(ctx context.Context, name string, job Job) {
	ctx, cancel := context.WithTimeout(ctx, jobRunDeadline)
	defer cancel()
	n, err := job(ctx)
	itemsDone.WithLabelValues(name).Add(float64(n))
	if err != nil && ctx.Err() == nil {
		jobErrors.WithLabelValues(name).Inc()
		slog.Error("job failed", "job", name, "err", err)
	}
}

// The times at which the open items of each job became due. Lag is measured from the oldest.
const (
	DueHolds    = `SELECT min(reserved_until) FROM orders WHERE status = 'reserved'`
	DuePayments = `SELECT min(next_check_at) FROM payments WHERE status IN ('creating', 'processing', 'unknown')`
	DueRefunds  = `SELECT min(next_check_at) FROM refunds WHERE status = 'requested'`
	DueMessages = `SELECT min(next_attempt_at) FROM outbox WHERE processed_at IS NULL`
)

// WithLag measures how far behind a job is before each round.
func WithLag(d *db.DB, name, due string, job Job) Job {
	return func(ctx context.Context) (int, error) {
		if err := measureLag(ctx, d, name, due); err != nil {
			return 0, err
		}
		return job(ctx)
	}
}

// ExpireHolds ends every hold that has run out and puts the units back on sale.
func ExpireHolds(d *db.DB, opts inventory.Options) Job {
	return func(ctx context.Context) (int, error) {
		total := 0
		for {
			n, err := expireBatch(ctx, d, opts)
			total += n
			if err != nil || n < sweepBatch {
				return total, err
			}
		}
	}
}

func measureLag(ctx context.Context, d *db.DB, name, due string) error {
	return d.WithConn(ctx, func(q db.Querier) error {
		var seconds float64
		err := q.QueryRow(ctx, `SELECT greatest(0, coalesce(extract(epoch FROM now() - (`+due+`)), 0))::float8`).Scan(&seconds)
		jobLag.WithLabelValues(name).Set(seconds)
		return err
	})
}

func expireBatch(ctx context.Context, d *db.DB, opts inventory.Options) (int, error) {
	if bugs.Enabled(bugs.SweeperNoLock) {
		return expireWithoutLock(ctx, d)
	}
	n := 0
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		expired, err := orders.ClaimExpired(ctx, tx, sweepBatch)
		if err != nil {
			return err
		}
		known := map[string]sales.Sale{}
		for _, o := range expired {
			sale, ok := known[o.SaleID]
			if !ok {
				if sale, err = sales.Get(ctx, tx, o.SaleID); err != nil {
					return err
				}
				known[o.SaleID] = sale
			}
			strategy, err := inventory.For(sale.Strategy, opts)
			if err != nil {
				return err
			}
			if _, _, err := inventory.Apply(ctx, tx, strategy, sale, o, orders.HoldExpired); err != nil {
				return err
			}
		}
		n = len(expired)
		return nil
	})
	if err != nil {
		return 0, err // rolled back, so nothing was finished
	}
	return n, nil
}

// expireWithoutLock is a planted bug: a checkout that is just finishing keeps its order but loses the unit.
func expireWithoutLock(ctx context.Context, d *db.DB) (int, error) {
	n := 0
	err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM orders WHERE status = 'reserved' AND reserved_until < now() LIMIT $1`, sweepBatch)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		n = len(ids)
		if _, err := tx.Exec(ctx, `UPDATE units SET status = 'available', order_id = NULL WHERE order_id = ANY($1)`, ids); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET status = 'expired', updated_at = now() WHERE id = ANY($1) AND status = 'reserved'`, ids)
		return err
	})
	return n, err
}

// RefreshHints copies the stock counts to Redis.
func RefreshHints(d *db.DB, rdb *redis.Client) Job {
	return func(ctx context.Context) (int, error) { return 0, hints.Refresh(ctx, d, rdb) }
}

// DeleteOldKeys removes idempotency records that no client will ask about any more.
func DeleteOldKeys(d *db.DB) Job {
	return func(ctx context.Context) (int, error) {
		var n int64
		err := d.WithConn(ctx, func(q db.Querier) (err error) {
			n, err = idempotency.DeleteOlderThan(ctx, q, keyLife)
			return err
		})
		return int(n), err
	}
}
