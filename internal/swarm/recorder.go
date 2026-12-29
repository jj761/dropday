package swarm

import (
	"bufio"
	"encoding/csv"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"dropday/internal/history"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// Latency is a set of percentiles in milliseconds.
type Latency struct {
	P50 float64 `json:"p50_ms"`
	P99 float64 `json:"p99_ms"`
	Max float64 `json:"max_ms"`
}

func newHistogram() *hdrhistogram.Histogram {
	return hdrhistogram.New(1, int64(time.Minute/time.Microsecond), 3)
}

func latencyOf(h *hdrhistogram.Histogram) Latency {
	ms := func(us int64) float64 { return float64(us) / 1000 }
	return Latency{ms(h.ValueAtQuantile(50)), ms(h.ValueAtQuantile(99)), ms(h.Max())}
}

// csvOutcomes are the per-second columns. Everything else is counted as "other".
var csvOutcomes = []string{"reserved", "already_have", "unavailable_db", "unavailable_hint", "sold_out", "busy", "unknown", "cancelled", "checkout", "status", "other"}

type second struct {
	arrivals int
	active   int64
	counts   map[string]int
	latency  *hdrhistogram.Histogram
}

// recorder is the single reader of all events. Because only one goroutine touches it, it needs no locks.
type recorder struct {
	opening  time.Duration // when the sale opens, on the simulator's clock
	file     *os.File
	out      *bufio.Writer
	buf      []byte
	seconds  map[int]*second
	outcomes map[string]int
	orders   map[string]struct{}
	reserve  *hdrhistogram.Histogram // every answered reserve
	won      *hdrhistogram.Histogram // reserves that got a unit
	requests int
}

func newRecorder(dir string, opening time.Duration) (*recorder, error) {
	f, err := os.Create(filepath.Join(filepath.Clean(dir), "history.jsonl"))
	if err != nil {
		return nil, err
	}
	return &recorder{
		opening: opening, file: f, out: bufio.NewWriterSize(f, 1<<20), seconds: map[int]*second{},
		outcomes: map[string]int{}, orders: map[string]struct{}{}, reserve: newHistogram(), won: newHistogram(),
	}, nil
}

func (r *recorder) second(at time.Duration) *second {
	n := int((at-r.opening+time.Hour)/time.Second) - 3600 // round down, also before the opening
	s := r.seconds[n]
	if s == nil {
		s = &second{counts: map[string]int{}, latency: newHistogram()}
		r.seconds[n] = s
	}
	return s
}

func (r *recorder) add(e history.Event) error {
	r.requests++
	r.outcomes[e.Op+":"+e.Outcome]++
	s := r.second(time.Duration(e.ReturnNS))
	s.counts[column(e)]++
	if e.Op == history.OpReserve && e.Outcome != history.Unknown {
		us := (e.ReturnNS - e.InvokeNS) / 1000
		_ = s.latency.RecordValue(us) // only fails above one minute, and requests time out long before
		_ = r.reserve.RecordValue(us)
		if e.Outcome == history.Reserved {
			r.orders[e.OrderID] = struct{}{} // a set, because a lost answer may only arrive as a replay
			if !e.Replayed {
				_ = r.won.RecordValue(us)
			}
		}
	}
	r.buf = e.AppendJSON(r.buf[:0])
	_, err := r.out.Write(r.buf)
	return err
}

func column(e history.Event) string {
	switch {
	case e.Outcome == history.Busy || e.Outcome == history.Unknown:
		return e.Outcome
	case e.Op == history.OpCheckout || e.Op == history.OpStatus:
		return e.Op
	}
	switch e.Outcome {
	case history.Reserved:
		if e.Replayed {
			return "other" // the unit was already counted with the original answer
		}
		return "reserved"
	case history.Unavailable:
		if e.Source == "hint" {
			return "unavailable_hint"
		}
		return "unavailable_db"
	case history.AlreadyHave, history.SoldOut, history.Cancelled:
		return e.Outcome
	}
	return "other"
}

func (r *recorder) close() error { return errors.Join(r.out.Flush(), r.file.Close()) }

func (r *recorder) writeSeconds(w io.Writer) error {
	out := csv.NewWriter(w)
	if err := out.Write(append(append([]string{"second", "arrivals", "active"}, csvOutcomes...), "reserve_p50_ms", "reserve_p99_ms")); err != nil {
		return err
	}
	first, last := 0, 0
	for n := range r.seconds {
		first, last = min(first, n), max(last, n)
	}
	for n := first; n <= last; n++ {
		s := r.seconds[n]
		if s == nil {
			s = &second{latency: newHistogram()}
		}
		row := []string{strconv.Itoa(n), strconv.Itoa(s.arrivals), strconv.FormatInt(s.active, 10)}
		for _, c := range csvOutcomes {
			row = append(row, strconv.Itoa(s.counts[c]))
		}
		l := latencyOf(s.latency)
		row = append(row, strconv.FormatFloat(l.P50, 'f', 1, 64), strconv.FormatFloat(l.P99, 'f', 1, 64))
		if err := out.Write(row); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}
