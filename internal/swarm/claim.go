package swarm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"dropday/internal/auth"
	"dropday/internal/history"
)

// ClaimConfig describes a contention test: a fixed number of workers reserve a unit and give it back at
// once, over and over. Units never run out, so all that is measured is how well claims run side by side.
type ClaimConfig struct {
	BaseURL string
	Sale    string
	AuthKey []byte
	Workers int
	WarmUp  time.Duration // not counted
	Measure time.Duration
}

// ClaimResult is what the workers achieved.
type ClaimResult struct {
	Workers   int     `json:"workers"`
	Seconds   float64 `json:"seconds"`
	Reserved  int     `json:"reserved"`
	PerSecond float64 `json:"per_second"`
	Latency   Latency `json:"latency"` // of successful reserves
	Refused   int     `json:"refused"` // reserves that got no unit: busy, none free, or no answer
}

// RunClaims carries out one contention test.
func RunClaims(ctx context.Context, cfg ClaimConfig) (ClaimResult, error) {
	start := time.Now()
	events, delays := make(chan history.Event, 1<<12), make(chan time.Duration, 1<<12)
	c := &client{http: newHTTPClient(), base: cfg.BaseURL, start: start, out: events, slots: make(chan struct{}, maxConnections), delays: delays}
	info, err := c.sale(ctx, cfg.Sale)
	<-delays
	if err != nil {
		return ClaimResult{}, fmt.Errorf("read sale: %w", err)
	}
	if info.Status != "live" {
		return ClaimResult{}, fmt.Errorf("sale %q is %q, not live", cfg.Sale, info.Status)
	}
	var runID [4]byte
	_, _ = rand.Read(runID[:])
	prefix := hex.EncodeToString(runID[:])

	working, stop := context.WithTimeout(ctx, cfg.WarmUp+cfg.Measure)
	defer stop()
	var workers sync.WaitGroup
	for i := range cfg.Workers {
		workers.Go(func() {
			id := fmt.Sprintf("claim%05d", i)
			b := &buyer{id: id, token: auth.Mint(cfg.AuthKey, id), keyPrefix: fmt.Sprintf("%s-%d", prefix, i),
				rng: seeded(1, uint64(i)), habits: &DefaultHabits, client: c, saleID: cfg.Sale} // #nosec G115 -- i is not negative
			for working.Err() == nil {
				// Requests use ctx, so that the last ones finish instead of being cut off.
				a := c.send(ctx, history.OpReserve, "POST", "/sales/"+cfg.Sale+"/reserve", b, b.newKey(), "")
				if a.OrderID != "" {
					b.cancel(ctx, a.OrderID)
				}
			}
		})
	}
	go func() {
		workers.Wait()
		close(events)
	}()

	from, to := int64(time.Since(start)+cfg.WarmUp), int64(0)
	to = from + int64(cfg.Measure)
	result, latency := ClaimResult{Workers: cfg.Workers, Seconds: cfg.Measure.Seconds()}, newHistogram()
	for events != nil {
		select {
		case <-delays:
		case e, ok := <-events:
			if !ok {
				events = nil
				break
			}
			if e.Op != history.OpReserve || e.ReturnNS < from || e.ReturnNS >= to {
				continue
			}
			if e.Outcome != history.Reserved {
				result.Refused++
				continue
			}
			result.Reserved++
			_ = latency.RecordValue((e.ReturnNS - e.InvokeNS) / 1000)
		}
	}
	if result.Reserved == 0 {
		return result, errors.New("nobody got a unit")
	}
	result.PerSecond, result.Latency = float64(result.Reserved)/result.Seconds, latencyOf(latency)
	return result, ctx.Err()
}
