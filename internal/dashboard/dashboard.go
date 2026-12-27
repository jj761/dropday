// Package dashboard serves the live audit results.
package dashboard

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"time"

	"dropday/internal/audit"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const pushEvery = 500 * time.Millisecond

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidDir reports whether name is a plain folder name that cannot point outside the runs folder.
func ValidDir(name string) bool { return safeName.MatchString(name) }

// Handler returns the auditor's routes. Timelines are written below runsDir.
func Handler(w *audit.Watcher, runsDir string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /stream", func(rw http.ResponseWriter, r *http.Request) { stream(rw, r, w) })
	mux.HandleFunc("POST /watch", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Sale string `json:"sale"`
			Dir  string `json:"dir"` // optional folder below runsDir for the timeline
		}
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4096)).Decode(&in); err != nil || in.Sale == "" {
			http.Error(rw, "sale is required", http.StatusBadRequest)
			return
		}
		file := ""
		if in.Dir != "" {
			if !ValidDir(in.Dir) {
				http.Error(rw, "dir must be a plain folder name", http.StatusBadRequest)
				return
			}
			file = filepath.Join(runsDir, in.Dir, "audit_timeline.jsonl")
		}
		w.Watch(in.Sale, file)
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /watch/{sale}", func(rw http.ResponseWriter, r *http.Request) {
		w.Forget(r.PathValue("sale"))
		rw.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// stream sends the latest reports as Server-Sent Events until the browser leaves.
func stream(rw http.ResponseWriter, r *http.Request, w *audit.Watcher) {
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache")
	out := http.NewResponseController(rw)
	ticker := time.NewTicker(pushEvery)
	defer ticker.Stop()
	for {
		data, err := json.Marshal(w.Latest())
		if err != nil {
			slog.Error("encode reports", "err", err)
			return
		}
		if _, err := fmt.Fprintf(rw, "data: %s\n\n", data); err != nil {
			return
		}
		if err := out.Flush(); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}
