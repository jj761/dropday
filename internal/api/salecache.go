package api

import (
	"context"
	"errors"
	"sync"
	"time"

	"dropday/internal/db"
	"dropday/internal/sales"
)

const saleCacheLife = 500 * time.Millisecond

// saleCache keeps sales in memory for a moment. Everyone asks about the same sale, and apart from
// final_sold_out, which never goes back, a sale does not change.
type saleCache struct {
	db      *db.DB
	mu      sync.Mutex
	entries map[string]cachedSale
}

type cachedSale struct {
	sale     sales.Sale
	err      error
	loadedAt time.Time
}

func newSaleCache(d *db.DB) *saleCache {
	return &saleCache{db: d, entries: map[string]cachedSale{}}
}

// get returns the sale and how long until it starts. The start is measured by the database clock,
// moved forward by the time since we read it, so replicas agree on when the sale opens.
func (c *saleCache) get(ctx context.Context, id string) (sales.Sale, time.Duration, error) {
	// Holding the lock while loading means one query answers everybody who is waiting.
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || time.Since(e.loadedAt) > saleCacheLife {
		e = cachedSale{loadedAt: time.Now()}
		e.err = c.db.WithConn(ctx, func(q db.Querier) (err error) {
			e.sale, err = sales.Get(ctx, q, id)
			return err
		})
		if e.err != nil && !errors.Is(e.err, sales.ErrNotFound) {
			return sales.Sale{}, 0, e.err // do not remember a database problem
		}
		if len(c.entries) > 1000 {
			clear(c.entries) // requests for made-up ids must not fill the memory
		}
		c.entries[id] = e
	}
	return e.sale, e.sale.StartsIn - time.Since(e.loadedAt), e.err
}

func (c *saleCache) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}
