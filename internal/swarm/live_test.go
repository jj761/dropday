package swarm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dropday/internal/history"
)

func TestASlowDashboardDelaysNobody(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	rec, err := newRecorder(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rec.close() }()
	l := newLive(t.Context(), srv.URL)
	started := time.Now()
	for range 100 {
		l.see(history.Event{User: "u1", Outcome: history.Reserved, UnitID: 1})
		l.send("s", 1, rec)
	}
	if took := time.Since(started); took > 200*time.Millisecond {
		t.Errorf("100 updates to a dead dashboard took %s", took)
	}
}

func TestLiveSendsTotalsAndSamples(t *testing.T) {
	got := make(chan liveCrowd, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var c liveCrowd
		_ = json.NewDecoder(r.Body).Decode(&c)
		got <- c
	}))
	defer srv.Close()
	rec, err := newRecorder(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rec.close() }()
	l := newLive(t.Context(), srv.URL)
	for i, e := range []history.Event{
		{Op: history.OpReserve, Outcome: history.Reserved, OrderID: "o1", UnitID: 7},
		{Op: history.OpReserve, Outcome: history.Reserved, OrderID: "o1", UnitID: 7, Replayed: true},
		{Op: history.OpReserve, Outcome: history.Busy}, {Op: history.OpReserve, Outcome: history.Unavailable}, {Op: history.OpReserve, Outcome: history.SoldOut},
	} {
		e.User, e.ReturnNS = "u1", int64(i)
		if err := rec.add(e); err != nil {
			t.Fatal(err)
		}
		l.see(e)
	}
	l.send("s", 3, rec)
	select {
	case c := <-got:
		if c.Sale != "s" || c.Active != 3 || c.GotUnit != 1 || c.ToldRetry != 2 || c.ToldSold != 1 || len(c.Samples) != 3 || c.Samples[0].Unit != 7 {
			t.Errorf("crowd = %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nothing arrived")
	}
}
