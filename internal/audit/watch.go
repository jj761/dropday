package audit

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"dropday/internal/db"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	violationGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dd_invariant_violations", Help: "Violations found in the latest audit.",
	}, []string{"invariant", "sale"})
	unitGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dd_units", Help: "Units by status.",
	}, []string{"status", "sale"})
	orderGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dd_orders", Help: "Orders by status.",
	}, []string{"status", "sale"})
	auditErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dd_audit_errors_total", Help: "Audits that could not be carried out.",
	})
)

// Watcher audits a set of sales over and over and remembers the latest report of each.
type Watcher struct {
	db     *db.DB
	mu     sync.Mutex
	files  map[string]string // sale -> timeline file, "" for none
	latest map[string]Report
}

// NewWatcher returns a Watcher that is not watching anything yet.
func NewWatcher(d *db.DB) *Watcher {
	return &Watcher{db: d, files: map[string]string{}, latest: map[string]Report{}}
}

// Watch starts auditing a sale. If timeline is not empty, every report is appended to that file.
func (w *Watcher) Watch(sale, timeline string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[sale] = timeline
}

// Forget stops auditing a sale.
func (w *Watcher) Forget(sale string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.files, sale)
	delete(w.latest, sale)
	for _, g := range []*prometheus.GaugeVec{violationGauge, unitGauge, orderGauge} {
		g.DeletePartialMatch(prometheus.Labels{"sale": sale})
	}
}

// Latest returns the most recent report of every watched sale.
func (w *Watcher) Latest() map[string]Report {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]Report, len(w.latest))
	for sale, r := range w.latest {
		out[sale] = r
	}
	return out
}

// Run audits every watched sale once per interval until ctx ends.
func (w *Watcher) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.round(ctx)
		}
	}
}

func (w *Watcher) round(ctx context.Context) {
	w.mu.Lock()
	files := make(map[string]string, len(w.files))
	for sale, file := range w.files {
		files[sale] = file
	}
	w.mu.Unlock()

	for sale, file := range files {
		r, err := Live(ctx, w.db, sale)
		if errors.Is(err, ErrNoSale) {
			w.Forget(sale)
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				auditErrors.Inc()
				slog.Error("audit failed", "sale", sale, "err", err)
			}
			continue
		}
		w.record(r, file)
	}
}

func (w *Watcher) record(r Report, file string) {
	w.mu.Lock()
	w.latest[r.Sale] = r
	w.mu.Unlock()

	for _, status := range []string{"available", "reserved", "sold"} {
		unitGauge.WithLabelValues(status, r.Sale).Set(float64(r.Units[status]))
	}
	for status, n := range r.Orders {
		orderGauge.WithLabelValues(status, r.Sale).Set(float64(n))
	}
	byInvariant := map[string]int{"I1": 0, "I2": 0, "I3": 0}
	for _, v := range r.Violations {
		byInvariant[v.Invariant] += v.Count
	}
	for invariant, n := range byInvariant {
		violationGauge.WithLabelValues(invariant, r.Sale).Set(float64(n))
	}
	if file != "" {
		if err := appendJSON(file, r); err != nil {
			slog.Error("write timeline", "file", file, "err", err)
		}
	}
}

func appendJSON(file string, v any) (err error) {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Clean(file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = f.Write(append(line, '\n'))
	return err
}
