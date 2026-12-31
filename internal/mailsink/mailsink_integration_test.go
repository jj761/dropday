//go:build integration

package mailsink_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"dropday/internal/mailsink"
	"dropday/internal/payfake"
	"dropday/internal/testdb"
)

func TestMessagesAreStoredOnce(t *testing.T) {
	d := testdb.With(t, payfake.Schema)
	sink := mailsink.New(d)
	srv := httptest.NewServer(sink.API())
	defer srv.Close()
	send := func(body string) int {
		resp, err := http.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	const good = `{"event_id":"00000000-0000-0000-0000-000000000001","order_id":"o1","kind":"order_confirmation"}`
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if code := send(good); code != 200 {
				t.Errorf("status %d", code)
			}
		})
	}
	wg.Wait()
	sink.Set(mailsink.Faults{Error5xx: 1})
	if code := send(good); code != 500 {
		t.Errorf("with the fault on: %d", code)
	}
	sink.Set(mailsink.Faults{})
	for _, bad := range []string{`{}`, `{"event_id":"x"}`, strings.Replace(good, "order_confirmation", "spam", 1)} {
		if code := send(bad); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	var rows, deliveries int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*), sum(deliveries) FROM messages`).Scan(&rows, &deliveries); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || deliveries != 10 {
		t.Errorf("%d messages from %d deliveries, want 1 from 10", rows, deliveries)
	}
}
