//go:build integration

package dashboard_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dropday/internal/audit"
	"dropday/internal/dashboard"
	"dropday/internal/testdb"
)

func TestWatchStreamsAndWritesTheTimeline(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	watching := make(chan struct{})
	// Wait for the watcher to stop, or it could write to the folder while the test deletes it.
	defer func() { cancel(); <-watching }()
	if _, err := d.Pool.Exec(ctx, `
		INSERT INTO sales (id, name, total_units, price_cents, strategy, starts_at) VALUES ('s', 'S', 2, 1, 'unit_rows', now());
		INSERT INTO units (sale_id, id, status) VALUES ('s', 1, 'available')`); err != nil { // one unit is missing
		t.Fatal(err)
	}
	runs := t.TempDir()
	if err := os.Mkdir(filepath.Join(runs, "run1"), 0o750); err != nil {
		t.Fatal(err)
	}
	w := audit.NewWatcher(d)
	go func() { defer close(watching); w.Run(ctx, 20*time.Millisecond) }()
	srv := httptest.NewServer(dashboard.Handler(w, runs))
	defer srv.Close()

	post := func(body string) int {
		resp, err := http.Post(srv.URL+"/watch", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, bad := range []string{`{}`, `{"sale":"s","dir":"../x"}`, `{"sale":"s","dir":"a/b"}`} {
		if got := post(bad); got != http.StatusBadRequest {
			t.Errorf("%s: status %d", bad, got)
		}
	}
	if got := post(`{"sale":"s","dir":"run1"}`); got != http.StatusNoContent {
		t.Fatalf("watch: status %d", got)
	}

	reqCtx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	lines := bufio.NewScanner(resp.Body)
	until := func(want ...string) {
		t.Helper()
		for lines.Scan() {
			if !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(lines.Text(), w) }) {
				return
			}
		}
		t.Errorf("the stream never showed %v", want)
	}
	until(`"invariant":"I1"`, `"points":[[`, `"crowd":null`)
	send := func(path, body string, want int) {
		t.Helper()
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s %s: status %d, want %d", path, body, resp.StatusCode, want)
		}
	}
	send("/crowd", `{"sale":"../x"}`, http.StatusBadRequest)
	send("/events", `{"text":""}`, http.StatusBadRequest)
	send("/crowd", `{"sale":"s","active":7,"samples":[{"user":"u1","outcome":"reserved","unit":3}]}`, http.StatusNoContent)
	send("/events", `{"text":"killed shop-2"}`, http.StatusNoContent)
	until(`"active":7`, `killed shop-2`)
	// Old numbers must disappear, not stand still.
	until(`"crowd":null`)
	page, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.HasPrefix(page.Header.Get("Content-Type"), "text/html") {
		t.Errorf("page: %d %s", page.StatusCode, page.Header.Get("Content-Type"))
	}
	raw, err := os.ReadFile(filepath.Join(runs, "run1", "audit_timeline.jsonl"))
	if err != nil || !strings.Contains(string(raw), `"invariant":"I1"`) {
		t.Errorf("timeline = %q, %v", raw, err)
	}
}
