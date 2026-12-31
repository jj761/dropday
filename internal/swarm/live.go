package swarm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"dropday/internal/history"
)

const (
	liveEvery   = 500 * time.Millisecond
	liveTimeout = 300 * time.Millisecond
	liveSamples = 5
)

// liveCrowd is what the dashboard hears about the buyers.
type liveCrowd struct {
	Sale      string       `json:"sale"`
	Active    int64        `json:"active"`
	PerSecond int          `json:"per_second"`
	GotUnit   int          `json:"got_unit"`
	ToldRetry int          `json:"told_retry"`
	ToldSold  int          `json:"told_sold"`
	Samples   []liveSample `json:"samples"`
}

type liveSample struct {
	User    string `json:"user"`
	Outcome string `json:"outcome"`
	Unit    int    `json:"unit,omitempty"`
}

// live shows the crowd on the dashboard. It is fed by the one goroutine that records everything, so no
// buyer ever does anything for it, and an update that cannot be sent at once is thrown away.
type live struct {
	out     chan liveCrowd
	samples []liveSample
	lastN   int
	lastAt  time.Time
}

func newLive(ctx context.Context, url string) *live {
	l := &live{out: make(chan liveCrowd, 1), lastAt: time.Now()}
	go func() {
		client := &http.Client{Timeout: liveTimeout}
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-l.out:
				post(ctx, client, url+"/crowd", c)
			}
		}
	}()
	return l
}

// post is best effort: nothing depends on the dashboard.
func post(ctx context.Context, client *http.Client, url string, c liveCrowd) {
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return
	}
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

// see remembers a few answers of each interval. The interesting ones are rare, so they go first.
func (l *live) see(e history.Event) {
	s := liveSample{e.User, e.Outcome, e.UnitID}
	switch e.Outcome {
	case history.Reserved, history.Cancelled, history.SoldOut:
	case history.Paid:
		s.Unit = 0
	case history.Unavailable, history.Busy:
		if len(l.samples) > 0 {
			return
		}
	default:
		return
	}
	if len(l.samples) < liveSamples {
		l.samples = append(l.samples, s)
	}
}

func (l *live) send(sale string, active int64, rec *recorder) {
	now := time.Now()
	c := liveCrowd{
		Sale: sale, Active: active, GotUnit: len(rec.orders), Samples: l.samples,
		PerSecond: int(float64(rec.requests-l.lastN) / now.Sub(l.lastAt).Seconds()),
		ToldRetry: rec.outcomes["reserve:unavailable"] + rec.outcomes["reserve:busy"], ToldSold: rec.outcomes["reserve:sold_out"],
	}
	l.samples, l.lastN, l.lastAt = nil, rec.requests, now
	select {
	case l.out <- c:
	default:
	}
}
