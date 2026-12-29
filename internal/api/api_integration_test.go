//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"dropday/internal/api"
	"dropday/internal/auth"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/payments"
	"dropday/internal/testdb"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var authKey = []byte("test-key")

type shop struct {
	t      *testing.T
	db     *db.DB
	redis  *redis.Client
	public *httptest.Server
	admin  *httptest.Server
}

func newShop(t *testing.T, redisAddr string) *shop {
	t.Helper()
	d := testdb.New(t)
	rdb := hints.NewRedis(redisAddr, hints.WritePatience)
	t.Cleanup(func() { _ = rdb.Close() })
	srv := api.New(api.Config{DB: d, Hints: hints.NewReader(rdb), AuthKey: authKey, AdminToken: "admin", AllowReset: true,
		Payments: &payments.Service{DB: d, Provider: payments.NewClient("http://127.0.0.1:1")}, WebhookKey: []byte("hook")})
	s := &shop{t: t, db: d, redis: rdb, public: httptest.NewServer(srv.Public()), admin: httptest.NewServer(srv.Admin())}
	t.Cleanup(s.public.Close)
	t.Cleanup(s.admin.Close)
	return s
}

func liveRedis(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("DD_TEST_REDIS")
	if addr == "" {
		t.Fatal("DD_TEST_REDIS is not set; run the tests with `task test:integration`")
	}
	return addr
}

type reply struct {
	status   int
	replayed bool
	body     map[string]any
}

func (s *shop) do(method, url, bearer, key, body string) reply {
	s.t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewBufferString(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Error(err)
		return reply{}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := reply{status: resp.StatusCode, replayed: resp.Header.Get("Idempotent-Replayed") == "true"}
	if err := json.Unmarshal(raw, &out.body); err != nil {
		s.t.Errorf("%s %s: body is not JSON: %s", method, url, raw)
	}
	return out
}

func (s *shop) as(user, method, path, key, body string) reply {
	s.t.Helper()
	return s.do(method, s.public.URL+path, auth.Mint(authKey, user), key, body)
}

// sale creates a sale with a random id, because all tests share one Redis.
func (s *shop) sale(units int, startsIn float64) string {
	s.t.Helper()
	id := "t-" + uuid.NewString()[:8]
	r := s.do("POST", s.admin.URL+"/admin/sales", "admin", "", fmt.Sprintf(
		`{"id":%q,"name":"Test","total_units":%d,"price_cents":100,"strategy":"unit_rows","starts_in_seconds":%g}`, id, units, startsIn))
	if r.status != http.StatusCreated {
		s.t.Fatalf("create sale: %+v", r)
	}
	return id
}

func (s *shop) reserve(user, sale, key string) reply {
	s.t.Helper()
	return s.as(user, "POST", "/sales/"+sale+"/reserve", key, "")
}

func (r reply) expect(t *testing.T, status int, code string) reply {
	t.Helper()
	got, _ := r.body["error"].(string)
	if r.status != status || got != code {
		t.Errorf("got %d %v, want %d %q", r.status, r.body, status, code)
	}
	return r
}

func TestReserveCancelAndReadAnOrder(t *testing.T) {
	s := newShop(t, liveRedis(t))
	sale := s.sale(1, 0)

	won := s.reserve("u1", sale, "k1").expect(t, 201, "")
	path := "/orders/" + won.body["order_id"].(string)
	if again := s.reserve("u1", sale, "k2").expect(t, 200, ""); again.body["already_have"] != true || again.body["order_id"] != won.body["order_id"] {
		t.Errorf("second reserve: %+v", again)
	}
	if r := s.reserve("u2", sale, "k1").expect(t, 409, "unavailable"); r.body["final"] != false || r.body["source"] != "db" {
		t.Errorf("no stock: %+v", r)
	}
	if r := s.as("u1", "GET", path, "", "").expect(t, 200, ""); r.body["status"] != "reserved" {
		t.Errorf("order: %+v", r)
	}
	s.as("u2", "GET", path, "", "").expect(t, 403, "not_your_order")
	s.as("u2", "DELETE", path, "", "").expect(t, 403, "not_your_order")
	s.as("u1", "DELETE", path, "", "").expect(t, 200, "")
	if r := s.as("u1", "DELETE", path, "", "").expect(t, 409, "invalid_state"); r.body["status"] != "cancelled" {
		t.Errorf("second cancel: %+v", r)
	}
	s.reserve("u2", sale, "k2").expect(t, 201, "")
}

func TestBadRequests(t *testing.T) {
	s := newShop(t, liveRedis(t))
	sale, early := s.sale(5, 0), s.sale(5, 60)
	url := s.public.URL + "/sales/" + sale + "/reserve"

	s.do("POST", url, "", "k", "").expect(t, 401, "unauthorized")
	s.do("POST", url, "u1.forged", "k", "").expect(t, 401, "unauthorized")
	s.reserve("u1", sale, "").expect(t, 400, "idempotency_key_required")
	s.reserve("u1", sale, "not ok").expect(t, 400, "idempotency_key_required")
	s.as("u1", "POST", "/sales/"+sale+"/reserve", "k", "{").expect(t, 400, "invalid_json")
	s.reserve("u1", "nope", "k").expect(t, 404, "sale_not_found")
	s.reserve("u1", early, "k").expect(t, 425, "too_early")
	s.as("u1", "GET", "/orders/not-a-uuid", "", "").expect(t, 404, "order_not_found")
	s.do("GET", s.admin.URL+"/admin/stats", "wrong", "", "").expect(t, 401, "unauthorized")
	s.do("POST", s.admin.URL+"/admin/sales", "admin", "", `{"id":"x"}`).expect(t, 400, "invalid_sale")
	s.do("POST", s.public.URL+"/auth/dev-login", "", "", `{"user_id":"a b"}`).expect(t, 400, "invalid_user_id")
}

func TestDevLoginTokenWorks(t *testing.T) {
	s := newShop(t, liveRedis(t))
	sale := s.sale(1, 0)
	login := s.do("POST", s.public.URL+"/auth/dev-login", "", "", `{"user_id":"me"}`).expect(t, 200, "")
	s.do("POST", s.public.URL+"/sales/"+sale+"/reserve", login.body["token"].(string), "k", "").expect(t, 201, "")
}

func TestFiftyIdenticalRequestsHaveOneEffect(t *testing.T) {
	for name, units := range map[string]int{"a unit is free": 100, "nothing is free": 1} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t, liveRedis(t))
			sale := s.sale(units, 0)
			want := 201
			if units == 1 {
				s.reserve("someone", sale, "k").expect(t, 201, "")
				want = 409
			}
			replies := make([]reply, 50)
			var wg sync.WaitGroup
			for i := range replies {
				wg.Go(func() { replies[i] = s.reserve("u1", sale, "same-key") })
			}
			wg.Wait()
			originals := 0
			for _, r := range replies {
				if !r.replayed {
					originals++
				}
				if r.status != want || fmt.Sprint(r.body["order_id"]) != fmt.Sprint(replies[0].body["order_id"]) {
					t.Errorf("answers differ: %+v", r)
				}
			}
			if originals != 1 {
				t.Errorf("%d requests were carried out, want 1 and 49 replays", originals)
			}
		})
	}
}

func TestKeyReuse(t *testing.T) {
	s := newShop(t, liveRedis(t))
	a, b := s.sale(5, 0), s.sale(5, 0)
	s.reserve("u1", a, "k").expect(t, 201, "")
	s.as("u1", "POST", "/sales/"+a+"/reserve", "k", `{"x":1}`).expect(t, 422, "idempotency_key_reused")
	s.reserve("u1", b, "k").expect(t, 422, "idempotency_key_reused")
	s.reserve("u2", a, "k").expect(t, 201, "") // keys belong to one user
}

func TestHints(t *testing.T) {
	s := newShop(t, liveRedis(t))
	ctx := context.Background()
	empty, full := s.sale(1, 0), s.sale(1, 0)
	s.reserve("u1", empty, "k").expect(t, 201, "")
	s.hintAnswer("u2", empty).expect(t, 409, "unavailable")
	s.reserve("u2", full, "k2").expect(t, 201, "")

	if _, err := s.db.Pool.Exec(ctx, `UPDATE sales SET final_sold_out = true WHERE id = $1`, empty); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond) // the replica's copy of the sale and of the old hint run out
	if r := s.hintAnswer("u3", empty).expect(t, 409, "sold_out"); r.body["final"] != true {
		t.Errorf("final answer: %+v", r)
	}
}

// hintAnswer refreshes the hints and reserves until the answer comes from a hint.
func (s *shop) hintAnswer(user, sale string) reply {
	s.t.Helper()
	var r reply
	for i := range 50 {
		if err := hints.Refresh(context.Background(), s.db, s.redis); err != nil {
			s.t.Fatal(err)
		}
		if r = s.reserve(user, sale, fmt.Sprintf("h%d", i)); r.body["source"] == "hint" {
			return r
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.t.Fatalf("no answer came from a hint, last was %+v", r)
	return r
}

func TestRedisDownOnlyMeansMoreQueries(t *testing.T) {
	s := newShop(t, "127.0.0.1:1") // nothing listens there
	sale := s.sale(10, 0)
	won := 0
	for i := range 15 {
		switch r := s.reserve(fmt.Sprintf("u%d", i), sale, "k"); r.status {
		case 201:
			won++
		case 409:
			if r.body["source"] != "db" {
				t.Errorf("unexpected source: %+v", r)
			}
		default:
			t.Errorf("unexpected answer: %+v", r)
		}
	}
	if won != 10 {
		t.Errorf("%d buyers got a unit, want 10", won)
	}
}

func TestResetDeletesASale(t *testing.T) {
	s := newShop(t, liveRedis(t))
	sale := s.sale(1, 0)
	s.reserve("u1", sale, "k").expect(t, 201, "")
	stats := s.do("GET", s.admin.URL+"/admin/stats", "admin", "", "")
	if got := fmt.Sprint(stats.body[sale]); got != "map[orders:map[reserved:1] units:map[reserved:1]]" {
		t.Errorf("stats = %s", got)
	}
	s.do("DELETE", s.admin.URL+"/admin/sales/"+sale, "admin", "", "").expect(t, 200, "")
	s.do("DELETE", s.admin.URL+"/admin/sales/"+sale, "admin", "", "").expect(t, 404, "sale_not_found")
	s.reserve("u1", sale, "k").expect(t, 404, "sale_not_found")
}

// When every connection is taken, requests that do not need the database must not wait for one.
func TestBusyDatabaseDoesNotBlockHintAnswers(t *testing.T) {
	s := newShop(t, liveRedis(t))
	sale := s.sale(1, 0)
	s.reserve("u1", sale, "k").expect(t, 201, "")
	s.hintAnswer("u2", sale)

	for range s.db.Pool.Config().MaxConns {
		c, err := s.db.Pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
	}
	time.Sleep(600 * time.Millisecond) // the copy of the sale is now due for a refresh
	keepHint(t, s.redis, sale)

	var wg sync.WaitGroup
	start := time.Now()
	for i := range 20 {
		wg.Go(func() { s.reserve(fmt.Sprintf("w%d", i), sale, "k").expect(t, 409, "unavailable") })
	}
	wg.Wait()
	if took := time.Since(start); took > time.Second {
		t.Errorf("answers took %v, so they waited for the database", took)
	}
}

func keepHint(t *testing.T, rdb *redis.Client, sale string) {
	t.Helper()
	if err := rdb.Set(context.Background(), "dd:{"+sale+"}:avail", 0, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
}
