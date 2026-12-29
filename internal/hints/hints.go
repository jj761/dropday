// Package hints keeps a rough stock count in Redis, so that most buyers can be told "nothing free"
// without asking Postgres. A hint is never proof: a wrong or missing one costs a retry or a query,
// not a wrong sale.
package hints

import (
	"context"
	"strconv"
	"sync"
	"time"

	"dropday/internal/db"

	"github.com/redis/go-redis/v9"
)

const (
	keyLife   = 2 * time.Second        // a hint nobody refreshes disappears quickly
	cacheLife = 100 * time.Millisecond // how long a replica trusts its own copy
	staleLife = time.Second            // how long to use an old copy while one request refreshes it
)

func availKey(sale string) string { return "dd:{" + sale + "}:avail" }
func finalKey(sale string) string { return "dd:{" + sale + "}:final" }

// Hint is what we believe about a sale.
type Hint struct {
	Known     bool // false when Redis is down or has no hint
	Available int
	Final     bool // every unit is sold; unlike the count, this one is reliable
}

// How long to wait for Redis. A buyer must not wait for something optional; the refresher can.
const (
	ReadPatience  = 100 * time.Millisecond
	WritePatience = time.Second
)

// NewRedis returns a client that gives up after the given time and does not retry.
func NewRedis(addr string, patience time.Duration) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr: addr, DialTimeout: patience, ReadTimeout: patience, WriteTimeout: patience,
		MaxRetries: -1, DialerRetries: 1,
	})
}

// Refresh copies the current stock of every sale from Postgres to Redis.
func Refresh(ctx context.Context, d *db.DB, rdb *redis.Client) error {
	type row struct {
		sale      string
		available int
		final     bool
	}
	var all []row
	err := d.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, `
			SELECT s.id, s.final_sold_out,
			       (SELECT count(*) FROM units u WHERE u.sale_id = s.id AND u.status = 'available')
			FROM sales s`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.sale, &r.final, &r.available); err != nil {
				return err
			}
			all = append(all, r)
		}
		return rows.Err()
	})
	if err != nil || len(all) == 0 {
		return err
	}
	_, err = rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, r := range all {
			p.Set(ctx, availKey(r.sale), r.available, keyLife)
			if r.final {
				p.Set(ctx, finalKey(r.sale), 1, keyLife)
			}
		}
		return nil
	})
	return err
}

// Reader serves hints from a short-lived local copy.
type Reader struct {
	rdb     *redis.Client
	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	refreshing sync.Mutex
	mu         sync.Mutex
	hint       Hint
	loadedAt   time.Time
}

// NewReader returns a Reader. A nil client means there are never any hints.
func NewReader(rdb *redis.Client) *Reader {
	return &Reader{rdb: rdb, entries: map[string]*entry{}}
}

// Get returns the hint for a sale. Only one request at a time asks Redis; the others use the
// previous copy. If that is too old, they wait for the new one, which takes no longer than the
// client's patience. Going on without a hint would send all of them to Postgres at once.
func (r *Reader) Get(ctx context.Context, sale string) Hint {
	if r.rdb == nil {
		return Hint{}
	}
	e := r.entry(sale)
	hint, age := e.read()
	if age < cacheLife {
		return hint
	}
	if !e.refreshing.TryLock() {
		if age < staleLife {
			return hint
		}
		e.refreshing.Lock()
	}
	defer e.refreshing.Unlock()
	if hint, age = e.read(); age < cacheLife {
		return hint // somebody else has just loaded it
	}
	hint = r.load(ctx, sale)
	e.write(hint)
	return hint
}

// Forget removes a sale's hints. It is used when a test sale is reset.
func (r *Reader) Forget(ctx context.Context, sale string) {
	if r.rdb != nil {
		r.rdb.Del(ctx, availKey(sale), finalKey(sale))
	}
	r.mu.Lock()
	delete(r.entries, sale)
	r.mu.Unlock()
}

func (r *Reader) load(ctx context.Context, sale string) Hint {
	vals, err := r.rdb.MGet(ctx, availKey(sale), finalKey(sale)).Result()
	if err != nil || len(vals) != 2 {
		return Hint{}
	}
	hint := Hint{Final: vals[1] != nil}
	if s, ok := vals[0].(string); ok {
		n, err := strconv.Atoi(s)
		hint.Known, hint.Available = err == nil, n
	}
	return hint
}

func (r *Reader) entry(sale string) *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[sale]
	if !ok {
		e = &entry{}
		r.entries[sale] = e
	}
	return e
}

func (e *entry) read() (Hint, time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hint, time.Since(e.loadedAt)
}

func (e *entry) write(h Hint) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hint, e.loadedAt = h, time.Now()
}
