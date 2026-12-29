package swarm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"dropday/internal/history"
)

// The shop must not be blamed for time that a request spends waiting inside the simulator.
func TestWaitingForAConnectionIsNotTheShopsLatency(t *testing.T) {
	t.Parallel()
	const answerTime = 200 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(answerTime)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	const requests = 4
	events, delays := make(chan history.Event, requests), make(chan time.Duration, requests)
	c := &client{http: newHTTPClient(), base: srv.URL, start: time.Now(), out: events, slots: make(chan struct{}, 1), delays: delays}
	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() { c.send(context.Background(), history.OpReserve, "POST", "/", &buyer{}, "k", "") })
	}
	wg.Wait()

	var longest time.Duration
	for range requests {
		if e := <-events; time.Duration(e.ReturnNS-e.InvokeNS) >= 2*answerTime {
			t.Errorf("latency %v includes the wait for a connection", time.Duration(e.ReturnNS-e.InvokeNS))
		}
		longest = max(longest, <-delays)
	}
	if longest < 2*answerTime {
		t.Errorf("longest delay = %v, want at least %v", longest, 2*answerTime)
	}
}
