package swarm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dropday/internal/history"
)

func TestArrivals(t *testing.T) {
	const users = 10_000
	a := Arrivals(users, 0.3, time.Minute, seeded(1, 0))
	if !slices.IsSorted(a) || a[0] < -spikeBefore || a[users-1] >= time.Minute {
		t.Fatalf("arrivals out of order or out of range: %v to %v", a[0], a[users-1])
	}
	early := 0
	for _, at := range a {
		if at < spikeAfter {
			early++
		}
	}
	// 3000 in the spike plus about 3 of 60 seconds' worth of the other 7000.
	if early < 3200 || early > 3500 {
		t.Errorf("%d buyers arrived in the rush, want about 3350", early)
	}
	if !slices.Equal(a, Arrivals(users, 0.3, time.Minute, seeded(1, 0))) {
		t.Error("the same seed gave a different crowd")
	}
}

// fakeShop answers each user's requests from a script, and remembers the keys they used.
type fakeShop struct {
	mu     sync.Mutex
	opens  time.Time
	script func(user string, n int) (int, string)
	keys   map[string][]string
	calls  map[string]int
}

func (f *fakeShop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sales/") {
		_ = json.NewEncoder(w).Encode(saleInfo{Status: "live", StartsAt: f.opens})
		return
	}
	user, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	f.mu.Lock()
	n := f.calls[user]
	f.calls[user]++
	f.keys[user] = append(f.keys[user], strings.TrimSpace(r.Method+" "+r.Header.Get("Idempotency-Key")))
	f.mu.Unlock()
	code, body := f.script(user, n)
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

// play runs a small crowd. Buyers who get a unit abandon it, unless the test changes that.
func play(t *testing.T, users int, change func(*Habits), script func(string, int) (int, string)) (*fakeShop, Summary, []history.Event) {
	t.Helper()
	shop := &fakeShop{opens: time.Now().Add(spikeBefore + 500*time.Millisecond), script: script, keys: map[string][]string{}, calls: map[string]int{}}
	srv := httptest.NewServer(shop)
	defer srv.Close()
	ms := time.Millisecond
	h := Habits{Patience: 200 * ms, MaxWait: 20 * ms, PollMin: ms, PollMax: 2 * ms, ResendMin: ms, ResendMax: 2 * ms,
		MaxResends: 3, ThinkMin: ms, ThinkMax: 2 * ms, Abandon: 1, StatusEvery: ms, StatusPatience: 200 * ms}
	change(&h)
	dir := t.TempDir()
	s, err := Run(context.Background(), Config{BaseURL: srv.URL, Sale: "s", Users: users, Duration: 50 * ms, Spike: 0.5, Seed: 7, AuthKey: []byte("k"), OutDir: dir, Habits: h})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var events []history.Event
	for lines := bufio.NewScanner(f); lines.Scan(); {
		var e history.Event
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if len(events) != s.Requests {
		t.Errorf("history has %d events, the summary says %d", len(events), s.Requests)
	}
	return shop, s, events
}

const wonBody = `{"order_id":"o1","unit_id":3,"status":"reserved"}`

func TestUnclearAnswersAreResentWithTheSameKey(t *testing.T) {
	t.Parallel()
	shop, s, events := play(t, 1, func(*Habits) {}, func(_ string, n int) (int, string) {
		switch n {
		case 0:
			return 503, `{"error":"busy","retry_after_ms":1}`
		case 1:
			return 502, `<html>bad gateway</html>`
		}
		return 201, wonBody
	})
	keys := shop.keys["u000001"]
	if len(keys) != 3 || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Errorf("keys = %v, want one key three times", keys)
	}
	if events[0].Outcome != history.Busy || events[1].Outcome != history.Unknown || events[2].UnitID != 3 || s.OrdersCreated != 1 {
		t.Errorf("events = %+v", events)
	}
}

func TestNoStockIsRetriedWithANewKeyUntilPatienceEnds(t *testing.T) {
	t.Parallel()
	shop, _, _ := play(t, 1, func(*Habits) {}, func(string, int) (int, string) {
		return 409, `{"error":"unavailable","final":false,"retry_after_ms":5,"source":"db"}`
	})
	keys := shop.keys["u000001"]
	if len(keys) < 4 || len(keys) > 60 {
		t.Errorf("%d attempts, want several but not endless", len(keys))
	}
	if unique := slices.Compact(slices.Clone(keys)); len(unique) != len(keys) {
		t.Errorf("a key was used for two attempts: %v", keys)
	}
}

func TestSoldOutBuyersLeave(t *testing.T) {
	t.Parallel()
	shop, _, _ := play(t, 1, func(*Habits) {}, func(string, int) (int, string) { return 409, `{"error":"sold_out","final":true}` })
	if n := shop.calls["u000001"]; n != 1 {
		t.Errorf("%d requests after a final answer, want 1", n)
	}
}

func TestDoubleClicksAndCancels(t *testing.T) {
	t.Parallel()
	shop, s, _ := play(t, 200, func(h *Habits) { h.DoubleClick, h.Abandon, h.Cancel = 0.5, 0.5, 0.5 }, func(user string, _ int) (int, string) {
		return 201, fmt.Sprintf(`{"order_id":"%s","unit_id":1,"status":"reserved"}`, user)
	})
	doubles := 0
	for _, keys := range shop.keys {
		if len(keys) > 1 && keys[0] == keys[1] {
			doubles++
		}
	}
	if doubles < 70 || doubles > 130 {
		t.Errorf("%d of 200 buyers double-clicked, want about half", doubles)
	}
	// The fake shop answers cancels with 201 too, so only the request itself is counted here.
	cancels := 0
	for outcome, n := range s.Outcomes {
		if strings.HasPrefix(outcome, "cancel:") {
			cancels += n
		}
	}
	if cancels < 70 || cancels > 130 {
		t.Errorf("%d of 200 buyers cancelled, want about half", cancels)
	}
	if s.OrdersCreated != 200 {
		t.Errorf("orders = %d", s.OrdersCreated)
	}
}

func TestPaying(t *testing.T) {
	t.Parallel()
	won := func(order string) string {
		return fmt.Sprintf(`{"order_id":%q,"unit_id":3,"status":"reserved"}`, order)
	}
	script := []struct {
		code int
		body string
	}{
		{201, won("o1")},
		{502, `bad gateway`}, // the checkout is sent again with the same key
		{202, `{"status":"payment_pending"}`},
		{200, `{"id":"o1","status":"payment_pending"}`},
		{503, `{"error":"busy"}`}, // no answer about the status, so the buyer looks again
		{200, `{"id":"o1","status":"payment_failed"}`},
		{201, won("o2")}, // and starts over
		{200, `{"status":"paid"}`},
	}
	shop, s, events := play(t, 1, func(h *Habits) { h.Abandon, h.TryAgain = 0, 1 }, func(_ string, n int) (int, string) {
		if n >= len(script) {
			return 500, `{}`
		}
		return script[n].code, script[n].body
	})
	keys := shop.keys["u000001"]
	if len(keys) != len(script) {
		t.Fatalf("%d requests, want %d: %v", len(keys), len(script), keys)
	}
	if keys[1] != keys[2] || keys[0] == keys[1] || keys[3] != "GET" || keys[6] == keys[0] || keys[7] == keys[1] {
		t.Errorf("keys = %v", keys)
	}
	var got []string
	for _, e := range events {
		got = append(got, e.Op+":"+e.Outcome+":"+e.OrderID)
	}
	want := []string{"reserve:reserved:o1", "checkout:unknown:o1", "checkout:payment_pending:o1", "status:payment_pending:o1", "status:busy:o1",
		"status:payment_failed:o1", "reserve:reserved:o2", "checkout:paid:o2"}
	if !slices.Equal(got, want) || s.OrdersCreated != 2 {
		t.Errorf("history = %v\nwant %v", got, want)
	}
}
