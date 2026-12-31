// Package swarm simulates the crowd. Every buyer is a goroutine that makes real HTTP requests and
// behaves like a person: impatient, forgetful, and quick to click twice.
package swarm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"dropday/internal/auth"
	"dropday/internal/history"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// maxLag is how late buyers may start, and how long requests may wait inside the simulator, before the run no longer shows the crowd we asked for.
const maxLag = 100 * time.Millisecond

// Config describes one run.
type Config struct {
	BaseURL    string
	Sale       string
	Users      int
	UserOffset int // first user number, so that two crowds do not share users
	Duration   time.Duration
	Spike      float64
	Seed       uint64
	AuthKey    []byte
	OutDir     string
	Habits     Habits
	LiveURL    string // dashboard that shows the crowd, "" for none
}

// Summary is the result of a run.
type Summary struct {
	Sale           string         `json:"sale"`
	Users          int            `json:"users"`
	Seed           uint64         `json:"seed"`
	StartsAt       time.Time      `json:"starts_at"`
	Seconds        float64        `json:"seconds"` // from the opening until the last buyer left
	Requests       int            `json:"requests"`
	PeakActive     int64          `json:"peak_active"`
	PeakMemoryMB   uint64         `json:"peak_memory_mb"`
	Lag            Latency        `json:"lag"`        // how late buyers started
	SendDelay      Latency        `json:"send_delay"` // how long requests waited for a connection of the simulator
	Valid          bool           `json:"valid"`      // the crowd arrived, and sent its requests, on time
	OrdersCreated  int            `json:"orders_created"`
	Outcomes       map[string]int `json:"outcomes"`
	ReserveLatency Latency        `json:"reserve_latency"`
	WonLatency     Latency        `json:"won_latency"`
}

type tick struct {
	at     time.Duration
	active int64
}

// Run plays the whole sale and writes history.jsonl, timeseries.csv and summary.json.
func Run(ctx context.Context, cfg Config) (Summary, error) {
	start := time.Now()
	events := make(chan history.Event, 1<<16)
	delays := make(chan time.Duration, 1<<16)
	c := &client{
		http: newHTTPClient(), base: cfg.BaseURL, start: start, out: events,
		slots: make(chan struct{}, maxConnections), delays: delays,
	}

	info, err := c.sale(ctx, cfg.Sale)
	if err != nil {
		return Summary{}, fmt.Errorf("read sale: %w", err)
	}
	if info.StartsAt.IsZero() {
		return Summary{}, fmt.Errorf("sale %q does not exist", cfg.Sale)
	}
	now := time.Now()
	opensAt := now.Add(info.StartsAt.Sub(now))
	if time.Until(opensAt) < spikeBefore {
		return Summary{}, errors.New("the sale opens too soon to simulate the rush before it")
	}
	rec, err := newRecorder(cfg.OutDir, opensAt.Sub(start))
	if err != nil {
		return Summary{}, err
	}

	// Keys are random per run. The seed repeats, and an old key would replay an old answer.
	var runID [4]byte
	_, _ = rand.Read(runID[:])
	prefix := hex.EncodeToString(runID[:])
	arrivals := Arrivals(cfg.Users, cfg.Spike, cfg.Duration, seeded(cfg.Seed, 0))

	var (
		buyers sync.WaitGroup
		active atomic.Int64
		lags   = make(chan time.Duration, 1<<16)
		ticks  = make(chan tick, 16)
		done   = make(chan struct{})
	)
	launch := func(i int, at time.Time) {
		buyers.Go(func() {
			lags <- time.Since(at)
			active.Add(1)
			defer active.Add(-1)
			id := fmt.Sprintf("u%06d", cfg.UserOffset+i+1)
			b := &buyer{
				id: id, token: auth.Mint(cfg.AuthKey, id), keyPrefix: fmt.Sprintf("%s-%d", prefix, i),
				rng: seeded(cfg.Seed, uint64(i)+1), habits: &cfg.Habits, client: c, saleID: cfg.Sale, opensAt: opensAt, // #nosec G115 -- i is not negative
			}
			b.run(ctx)
		})
	}
	go func() {
		defer close(done)
		for i, offset := range arrivals {
			at := opensAt.Add(offset)
			if wait := time.Until(at); wait > 0 && !sleep(ctx, wait) {
				break
			}
			launch(i, at)
		}
		buyers.Wait()
	}()
	go sample(start, &active, ticks, done)

	s := Summary{Sale: cfg.Sale, Users: cfg.Users, Seed: cfg.Seed, StartsAt: info.StartsAt}
	lag, delay := newHistogram(), newHistogram()
	var writeErr error
	var show *live
	var showNow <-chan time.Time // stays silent without a dashboard
	if cfg.LiveURL != "" {
		liveCtx, stop := context.WithCancel(ctx)
		defer stop()
		show = newLive(liveCtx, cfg.LiveURL)
		ticker := time.NewTicker(liveEvery)
		defer ticker.Stop()
		showNow = ticker.C
	}
	take := func(e history.Event) {
		if show != nil {
			show.see(e)
		}
		if err := rec.add(e); err != nil && writeErr == nil {
			writeErr = err
		}
	}
	record := func(h *hdrhistogram.Histogram, d time.Duration) {
		_ = h.RecordValue(min(max(1, d.Microseconds()), h.HighestTrackableValue()))
	}
	for running := true; running; {
		select {
		case e := <-events:
			take(e)
		case d := <-lags:
			record(lag, d)
		case d := <-delays:
			record(delay, d)
		case t := <-ticks:
			rec.second(t.at).active = t.active
			s.PeakActive = max(s.PeakActive, t.active)
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			s.PeakMemoryMB = max(s.PeakMemoryMB, m.Sys>>20)
		case <-showNow:
			show.send(cfg.Sale, active.Load(), rec)
		case <-done:
			running = false
		}
	}
	// Every sender has finished, so what is still buffered is all there is.
	for len(events) > 0 {
		take(<-events)
	}
	for len(lags) > 0 {
		record(lag, <-lags)
	}
	for len(delays) > 0 {
		record(delay, <-delays)
	}
	for _, offset := range arrivals {
		rec.second(rec.opening+offset).arrivals++
	}
	if err := errors.Join(writeErr, rec.close(), ctx.Err()); err != nil {
		return Summary{}, err
	}
	s.Seconds = time.Since(opensAt).Seconds()
	s.Requests, s.OrdersCreated, s.Outcomes = rec.requests, len(rec.orders), rec.outcomes
	s.Lag, s.SendDelay = latencyOf(lag), latencyOf(delay)
	s.ReserveLatency, s.WonLatency = latencyOf(rec.reserve), latencyOf(rec.won)
	s.Valid = max(s.Lag.P99, s.SendDelay.P99) <= float64(maxLag.Milliseconds())
	return s, writeResults(cfg.OutDir, rec, s)
}

func seeded(seed, stream uint64) *mrand.Rand {
	return mrand.New(mrand.NewPCG(seed, stream)) // #nosec G404 -- runs must be repeatable
}

func sample(start time.Time, active *atomic.Int64, ticks chan<- tick, done <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for n := 1; ; n++ {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		t := tick{time.Since(start), active.Load()}
		select {
		case ticks <- t:
		case <-done:
			return
		}
		if n%10 == 0 {
			slog.Info("crowd", "active", t.active)
		}
	}
}

func writeResults(dir string, rec *recorder, s Summary) (err error) {
	f, err := os.Create(filepath.Join(filepath.Clean(dir), "timeseries.csv"))
	if err != nil {
		return err
	}
	if err := errors.Join(rec.writeSeconds(f), f.Close()); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "summary.json"), append(raw, '\n'), 0o600)
}
