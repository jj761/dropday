// Package dashboard serves the live audit results.
package dashboard

import (
	_ "embed" // for the page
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

//go:embed index.html
var page []byte

// update is one message to the browser.
type update struct {
	First  bool                  `json:"first"`
	Sales  map[string]saleUpdate `json:"sales"`
	Events []Event               `json:"events"`
}

type saleUpdate struct {
	Report audit.Report  `json:"report"`
	Crowd  *Crowd        `json:"crowd"`
	Points []audit.Point `json:"points"` // new since the last message
}

const pushEvery = 500 * time.Millisecond

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidDir reports whether name is a plain folder name that cannot point outside the runs folder.
func ValidDir(name string) bool { return safeName.MatchString(name) }

// Handler returns the auditor's routes. Timelines are written below runsDir.
func Handler(w *audit.Watcher, runsDir string) http.Handler {
	mux, b := http.NewServeMux(), &board{crowds: map[string]Crowd{}}
	mux.HandleFunc("GET /{$}", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = rw.Write(page)
	})
	mux.HandleFunc("POST /crowd", b.postCrowd)
	mux.HandleFunc("POST /events", b.postEvent)
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /stream", func(rw http.ResponseWriter, r *http.Request) { stream(rw, r, w, b) })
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
func stream(rw http.ResponseWriter, r *http.Request, w *audit.Watcher, b *board) {
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache")
	out := http.NewResponseController(rw)
	ticker := time.NewTicker(pushEvery)
	defer ticker.Stop()
	sent := map[string]int{} // how much of each sale's curve this browser has
	for first := true; ; first = false {
		now := update{First: first, Sales: map[string]saleUpdate{}, Events: b.recent()}
		latest := w.Latest()
		for sale := range sent {
			if _, ok := latest[sale]; !ok {
				delete(sent, sale) // if it comes back, the browser needs its whole curve
			}
		}
		for sale, report := range latest {
			u := saleUpdate{Report: report, Crowd: b.crowd(sale)}
			u.Points, sent[sale] = w.Trail(sale, sent[sale])
			now.Sales[sale] = u
		}
		data, err := json.Marshal(now)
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
