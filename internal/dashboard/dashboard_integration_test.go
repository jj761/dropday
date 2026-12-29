//go:build integration

package dashboard_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

	reqCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	seen := false
	for lines := bufio.NewScanner(resp.Body); !seen && lines.Scan(); {
		seen = strings.Contains(lines.Text(), `"invariant":"I1"`)
	}
	if !seen {
		t.Error("the stream never showed the violation")
	}
	raw, err := os.ReadFile(filepath.Join(runs, "run1", "audit_timeline.jsonl"))
	if err != nil || !strings.Contains(string(raw), `"invariant":"I1"`) {
		t.Errorf("timeline = %q, %v", raw, err)
	}
}
