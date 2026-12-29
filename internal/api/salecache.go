package api

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"dropday/internal/db"
	"dropday/internal/sales"
)

const saleCacheLife = 500 * time.Millisecond

// saleCache keeps sales in memory for a moment. Everyone asks about the same sale, and apart from
// final_sold_out, which never goes back, a sale does not change.
//
// A sale is refreshed in the background, one refresh at a time, while requests go on with the copy
// they have. They must never wait for it: when the database is overloaded, the refresh may be waiting
// for a connection, and then the whole crowd would stand in line behind it.
type saleCache struct {
	db      *db.DB
	mu      sync.Mutex
	entries map[string]*cachedSale
}

type cachedSale struct {
	loading sync.Mutex // held while asking the database

	mu       sync.Mutex // guards the rest, never held for long
	loaded   bool
	sale     sales.Sale
	missing  bool
	loadedAt time.Time
}

func newSaleCache(d *db.DB) *saleCache {
	return &saleCache{db: d, entries: map[string]*cachedSale{}}
}

// get returns the sale and how long until it starts. The start is measured by the database clock,
// moved forward by the time since we read it, so replicas agree on when the sale opens.
func (c *saleCache) get(ctx context.Context, id string) (sales.Sale, time.Duration, error) {
	e := c.entry(id)
	if loaded, age := e.state(); !loaded {
		// Nothing to show yet, so the first requests do have to wait for one of them to load it.
		e.loading.Lock()
		defer e.loading.Unlock()
		if loaded, _ = e.state(); !loaded {
			if err := c.load(ctx, e, id); err != nil {
				return sales.Sale{}, 0, err
			}
		}
	} else if age > saleCacheLife && e.loading.TryLock() {
		go c.refresh(context.WithoutCancel(ctx), e, id)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.missing {
		return sales.Sale{}, 0, sales.ErrNotFound
	}
	return e.sale, e.sale.StartsIn - time.Since(e.loadedAt), nil
}

// refresh must be called with e.loading held, and releases it. If it fails, the old copy stays in use
// and a later request tries again.
func (c *saleCache) refresh(ctx context.Context, e *cachedSale, id string) {
	defer e.loading.Unlock()
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := c.load(ctx, e, id); err != nil {
		slog.Warn("could not refresh the sale", "sale", id, "err", err)
	}
}

func (c *saleCache) load(ctx context.Context, e *cachedSale, id string) error {
	var sale sales.Sale
	var readAt time.Time
	err := c.db.WithConn(ctx, func(q db.Querier) (err error) {
		sale, err = sales.Get(ctx, q, id)
		readAt = time.Now() // after the answer: a slow read may delay the opening a little, never bring it forward
		return err
	})
	if err != nil && !errors.Is(err, sales.ErrNotFound) {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loaded, e.sale, e.missing, e.loadedAt = true, sale, err != nil, readAt
	return nil
}

func (e *cachedSale) state() (loaded bool, age time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loaded, time.Since(e.loadedAt)
}

func (c *saleCache) entry(id string) *cachedSale {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok {
		if len(c.entries) > 1000 {
			clear(c.entries) // requests for made-up ids must not fill the memory
		}
		e = &cachedSale{}
		c.entries[id] = e
	}
	return e
}

func (c *saleCache) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}
