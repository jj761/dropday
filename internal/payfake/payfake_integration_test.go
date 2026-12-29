//go:build integration

package payfake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"dropday/internal/payfake"
	"dropday/internal/signature"
	"dropday/internal/testdb"
)

var (
	ctx        = context.Background()
	webhookKey = []byte("hook")
)

type hook struct {
	EventID string `json:"event_id"`
	Type    string `json:"type"`
	OrderID string `json:"order_id"`
	Seq     int    `json:"seq"`
	Amount  int    `json:"amount"`
}

// On a reused connection Go quietly repeats a request that got no answer. A new one for each request
// makes sure that every injected fault is seen.
var client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// provider is a running payfake together with a shop that writes down every webhook it accepts.
type provider struct {
	t     *testing.T
	fake  *payfake.Server
	url   string
	mu    sync.Mutex
	hooks []hook
	fails int // how many deliveries to refuse first
}

func start(t *testing.T, change func(*payfake.Settings)) *provider {
	t.Helper()
	p := &provider{t: t}
	shop := httptest.NewServer(http.HandlerFunc(p.receive))
	t.Cleanup(shop.Close)
	p.fake = payfake.New(payfake.Config{DB: testdb.With(t, payfake.Schema), WebhookURL: shop.URL, WebhookKey: webhookKey, Seed: 1})
	p.set(change)
	api := httptest.NewServer(p.fake.API())
	t.Cleanup(api.Close)
	p.url = api.URL
	return p
}

// set starts from a provider that answers at once and never declines.
func (p *provider) set(change func(*payfake.Settings)) {
	p.t.Helper()
	var s payfake.Settings
	if change != nil {
		change(&s)
	}
	if err := p.fake.Set(s); err != nil {
		p.t.Fatal(err)
	}
}

func (p *provider) receive(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fails > 0 {
		p.fails--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err := signature.Verify(webhookKey, body, r.Header.Get(signature.Header), time.Now()); err != nil {
		p.t.Errorf("webhook signature: %v", err)
	}
	var h hook
	if err := json.Unmarshal(body, &h); err != nil {
		p.t.Error(err)
	}
	p.hooks = append(p.hooks, h)
}

// do returns status 0 when the connection was closed without an answer.
func (p *provider) do(method, path, key, body string) (int, map[string]any) {
	p.t.Helper()
	req, err := http.NewRequest(method, p.url+path, bytes.NewBufferString(body))
	if err != nil {
		p.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		p.t.Errorf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, out
}

func (p *provider) create(key string, amount int) (int, map[string]any) {
	p.t.Helper()
	return p.do("POST", "/v1/payment_intents", key, fmt.Sprintf(`{"order_id":"o-%s","amount":%d,"currency":"INR"}`, key, amount))
}

func (p *provider) charged(key string, amount int) string {
	p.t.Helper()
	_, i := p.create(key, amount)
	p.finalize()
	id, _ := i["id"].(string)
	if _, got := p.do("GET", "/v1/payment_intents/"+id, "", ""); got["status"] != "succeeded" {
		p.t.Fatalf("intent = %v, want succeeded", got)
	}
	return id
}

func (p *provider) finalize() {
	p.t.Helper()
	if _, err := p.fake.Finalize(ctx); err != nil {
		p.t.Fatal(err)
	}
}

func (p *provider) deliver() int {
	p.t.Helper()
	n, err := p.fake.Deliver(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	return n
}

func (p *provider) stats() payfake.Stats {
	p.t.Helper()
	s, err := p.fake.Stats(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	return s
}

func TestCreateIsIdempotent(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	ids := make(chan any, 20)
	var wg sync.WaitGroup
	for range cap(ids) {
		wg.Go(func() {
			code, i := p.create("k", 100)
			if code != 200 || i["status"] != "processing" {
				t.Errorf("create: %d %v", code, i)
			}
			ids <- i["id"]
		})
	}
	wg.Wait()
	first := <-ids
	for range cap(ids) - 1 {
		if id := <-ids; id != first {
			t.Errorf("one key made intents %v and %v", first, id)
		}
	}
	if code, body := p.create("k", 101); code != 409 {
		t.Errorf("same key, other amount: %d %v", code, body)
	}
	if code, _ := p.create("", 100); code != 400 {
		t.Errorf("no key: %d", code)
	}
	if code, _ := p.do("GET", "/v1/payment_intents?idempotency_key=nope", "", ""); code != 404 {
		t.Errorf("unknown key: %d", code)
	}
	if code, i := p.do("GET", "/v1/payment_intents?idempotency_key=k", "", ""); code != 200 || i["id"] != first {
		t.Errorf("find by key: %d %v", code, i)
	}
}

func TestResultIsAnnouncedOnce(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	p.charged("a", 100)
	p.set(func(s *payfake.Settings) { s.DeclineRate = 1 })
	p.create("b", 100)
	p.finalize()
	p.finalize()
	p.deliver()
	if n := p.deliver(); n != 0 {
		t.Errorf("%d webhooks were sent again after they were accepted", n)
	}
	got := map[string]string{}
	for _, h := range p.hooks {
		got[h.OrderID] = fmt.Sprintf("%s %d %d", h.Type, h.Seq, h.Amount)
	}
	if len(p.hooks) != 2 || got["o-a"] != "payment_intent.succeeded 1 100" || got["o-b"] != "payment_intent.failed 1 100" {
		t.Errorf("webhooks = %v", got)
	}
}

func TestCancelledIntentNeverSucceeds(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	for i := range 40 {
		_, intent := p.create(fmt.Sprint(i), 100)
		path := "/v1/payment_intents/" + intent["id"].(string)
		var wg sync.WaitGroup
		wg.Go(p.finalize)
		_, answer := p.do("POST", path+"/cancel", "", "")
		wg.Wait()
		p.finalize()
		if answer["status"] != "canceled" && answer["status"] != "succeeded" {
			t.Fatalf("cancel answered %v, which is not final", answer)
		}
		if _, now := p.do("GET", path, "", ""); now["status"] != answer["status"] || now["seq"] != float64(1) {
			t.Fatalf("cancel answered %v, later it was %v", answer, now)
		}
	}
	if code, _ := p.do("POST", "/v1/payment_intents/nope/cancel", "", ""); code != 404 {
		t.Errorf("cancel of an unknown intent: %d", code)
	}
}

func TestRefunds(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	id := p.charged("a", 100)
	refund := func(key, intent string, amount int) (int, map[string]any) {
		return p.do("POST", "/v1/refunds", key, fmt.Sprintf(`{"intent_id":%q,"amount":%d}`, intent, amount))
	}
	_, waiting := p.create("b", 100)
	if code, _ := refund("early", waiting["id"].(string), 100); code != 409 {
		t.Errorf("refund before the charge: %d", code)
	}
	if code, _ := refund("r0", id, 101); code != 409 {
		t.Errorf("refund of more than was charged: %d", code)
	}
	_, first := refund("r1", id, 60)
	if code, again := refund("r1", id, 60); code != 200 || again["id"] != first["id"] {
		t.Errorf("same refund again: %d %v, want %v", code, again, first)
	}
	if code, _ := refund("r1", id, 40); code != 409 {
		t.Errorf("same key, other amount: %d", code)
	}
	if code, _ := refund("r2", id, 41); code != 409 {
		t.Errorf("refunds adding up to more than the charge: %d", code)
	}
	p.finalize()
	p.deliver()
	if _, r := p.do("GET", "/v1/refunds?idempotency_key=r1", "", ""); r["status"] != "succeeded" {
		t.Errorf("refund = %v", r)
	}
	seen := false
	for _, h := range p.hooks {
		seen = seen || h.Type == "refund.succeeded" && h.OrderID == "o-a" && h.Seq == 2 && h.Amount == 60
	}
	if !seen {
		t.Errorf("no webhook about the refund: %+v", p.hooks)
	}
}

func TestLostAnswers(t *testing.T) {
	t.Parallel()
	exists := func(p *provider, key string) bool {
		p.set(nil)
		code, _ := p.do("GET", "/v1/payment_intents?idempotency_key="+key, "", "")
		return code == 200
	}
	p := start(t, func(s *payfake.Settings) { s.CreateDropBefore = 1 })
	if code, _ := p.create("before", 100); code != 0 || exists(p, "before") {
		t.Errorf("drop before: status %d, want no answer and no intent", code)
	}
	p.set(func(s *payfake.Settings) { s.CreateDropAfter = 1 })
	if code, _ := p.create("after", 100); code != 0 || !exists(p, "after") {
		t.Errorf("drop after: status %d, want no answer but an intent", code)
	}
	p.set(func(s *payfake.Settings) { s.Error5xx = 1 })
	if code, _ := p.create("500", 100); code != 500 || exists(p, "500") {
		t.Errorf("error: status %d, want 500 and no intent", code)
	}
	p.set(func(s *payfake.Settings) { s.Outage = true })
	if code, _ := p.do("GET", "/v1/payment_intents?idempotency_key=after", "", ""); code != 0 {
		t.Errorf("outage: status %d, want no answer", code)
	}
	p.set(func(s *payfake.Settings) { s.LatencyMS = payfake.Range{Min: 150, Max: 150} })
	began := time.Now()
	p.do("GET", "/v1/payment_intents?idempotency_key=after", "", "")
	if took := time.Since(began); took < 150*time.Millisecond {
		t.Errorf("latency: answered after %v", took)
	}
	for fault, n := range map[string]int{"create_drop_before": 1, "create_drop_after": 1, "error_5xx": 1, "outage": 1} {
		if got := p.stats().Faults[fault]; got != n {
			t.Errorf("%s was counted %d times, want %d", fault, got, n)
		}
	}
}

func TestWebhookFaults(t *testing.T) {
	t.Parallel()
	p := start(t, func(s *payfake.Settings) { s.WebhookDrop = 1 })
	p.charged("dropped", 100)
	if n := p.deliver(); n != 0 || p.stats().PendingWebhooks != 0 {
		t.Errorf("a dropped webhook was delivered or is still waiting")
	}
	p.set(func(s *payfake.Settings) { s.WebhookDuplicate = 1 })
	p.charged("twice", 100)
	if n := p.deliver(); n != 2 || len(p.hooks) != 2 || p.hooks[0].EventID != p.hooks[1].EventID {
		t.Errorf("duplicate: %d deliveries, %+v; want the same event twice", n, p.hooks)
	}
	p.set(func(s *payfake.Settings) { s.WebhookDelayMS = payfake.Range{Min: 60_000, Max: 60_000} })
	p.charged("late", 100)
	if n := p.deliver(); n != 0 || p.stats().PendingWebhooks != 1 {
		t.Errorf("a delayed webhook was delivered at once")
	}
}

func TestWebhookIsRetriedUntilAccepted(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	p.fails = 2
	p.charged("a", 100)
	deadline := time.Now().Add(20 * time.Second)
	for tries := 0; len(p.hooks) == 0; tries += p.deliver() {
		if time.Now().After(deadline) {
			t.Fatalf("not accepted after %d tries", tries)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if p.stats().PendingWebhooks != 0 {
		t.Error("the webhook is still waiting after it was accepted")
	}
}

func TestAdmin(t *testing.T) {
	t.Parallel()
	p := start(t, nil)
	admin := httptest.NewServer(p.fake.Admin())
	defer admin.Close()
	p.url = admin.URL
	if code, _ := p.do("POST", "/admin/faults", "", `{"webhook_drop":0.3}`); code != 200 {
		t.Fatalf("set: %d", code)
	}
	if code, s := p.do("PATCH", "/admin/faults", "", `{"outage":true}`); code != 200 || s["webhook_drop"] != 0.3 || s["outage"] != true {
		t.Errorf("patch must keep the rest: %d %v", code, s)
	}
	if _, s := p.do("POST", "/admin/faults", "", `{}`); s["webhook_drop"] != 0.0 || s["outage"] != false || s["decline_rate"] != 0.03 {
		t.Errorf("post must start from the defaults: %v", s)
	}
	for _, bad := range []string{`{"webhook_drop":1.5}`, `{"webhook_drp":0.5}`, `{"latency_ms":{"min":5,"max":1}}`} {
		if code, _ := p.do("POST", "/admin/faults", "", bad); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if code, _ := p.do("POST", "/admin/reset", "", ""); code != 200 {
		t.Errorf("reset: %d", code)
	}
}
