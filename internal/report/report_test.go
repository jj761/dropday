package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dropday/internal/audit"
	"dropday/internal/swarm"
)

var opens = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func sample(second, available, oversold int) audit.Report {
	r := audit.Report{At: opens.Add(time.Duration(second) * time.Second), StartsAt: opens,
		Units: map[string]int{"available": available, "reserved": 100 - available}, Oversold: oversold}
	if oversold > 0 {
		r.Violations = []audit.Violation{{Invariant: "I2", Count: oversold, Samples: []string{"unit 1 is held by 2 live orders"}}}
	}
	return r
}

func write(t *testing.T, dir, name string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T, run Run, s swarm.Summary, timeline []audit.Report, final audit.Report) Result {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "run.json", run)
	write(t, dir, "summary.json", s)
	write(t, dir, "audit_final.json", final)
	var lines []string
	for _, a := range timeline {
		raw, _ := json.Marshal(a)
		lines = append(lines, string(raw))
	}
	for name, content := range map[string]string{
		"audit_timeline.jsonl": strings.Join(lines, "\n"),
		"timeseries.csv":       "second,arrivals,reserved\n0,5,60\n1,5,30\n2,5,10\n3,5,7\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Build(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "units.png")); err != nil || info.Size() == 0 {
		t.Errorf("no chart: %v", err)
	}
	return r
}

// goodFinal is a final audit that looked at everything and found nothing wrong.
var goodFinal = audit.Report{Checked: []string{"I1", "I2", "I3", "I4", "I5", "I6", "I7"}, Orders: map[string]int{"paid": 90}, Coverage: &audit.Coverage{Refunds: 4}}

var goodSummary = swarm.Summary{Users: 1000, Valid: true, Outcomes: map[string]int{"reserve:reserved": 150, "reserve:busy": 50, "cancel:cancelled": 100}}

func TestNumbers(t *testing.T) {
	r := build(t, Run{Experiment: "X", Strategy: "unit_rows", Units: 100}, goodSummary,
		[]audit.Report{sample(-1, 100, 0), sample(1, 40, 0), sample(2, 0, 0), sample(3, 0, 0)}, goodFinal)
	if r.SecondsToSellOut != 2 || r.ReservesPerSecond != 45 { // 60 + 30 in the first two seconds
		t.Errorf("sold out after %g s at %g/s, want 2 s at 45/s", r.SecondsToSellOut, r.ReservesPerSecond)
	}
	if got := r.EarlyReservesRate * 30; got < 106.9 || got > 107.1 {
		t.Errorf("%g reserves in the first 30 seconds, want 107", got)
	}
	if r.BusyShare != 0.25 { // cancels are not reserve requests
		t.Errorf("busy share = %g, want 0.25", r.BusyShare)
	}
	if len(r.Problems) != 0 {
		t.Errorf("problems = %v", r.Problems)
	}
}

func TestProblemsAreReported(t *testing.T) {
	late := goodSummary
	late.Valid = false
	soldOut, never := sample(2, 0, 0), sample(2, 1, 0)
	final := func(change func(*audit.Report)) audit.Report {
		r := goodFinal
		change(&r)
		return r
	}
	for name, c := range map[string]struct {
		run      Run
		summary  swarm.Summary
		timeline []audit.Report
		final    audit.Report
		want     string
	}{
		"late crowd":          {Run{}, late, []audit.Report{soldOut}, goodFinal, "started late"},
		"stock left":          {Run{ExpectSoldOut: true}, goodSummary, []audit.Report{never}, goodFinal, "never took every unit"},
		"oversold":            {Run{}, goodSummary, []audit.Report{sample(2, 0, 3)}, goodFinal, "1 of 1 audits"},
		"final violation":     {Run{}, goodSummary, []audit.Report{soldOut}, final(func(r *audit.Report) { r.Violations = []audit.Violation{{Count: 2}} }), "final audit found 2"},
		"naive did not break": {Run{ExpectOversold: true}, goodSummary, []audit.Report{soldOut}, goodFinal, "expected overselling"},
		"money not checked":   {Run{}, goodSummary, []audit.Report{soldOut}, final(func(r *audit.Report) { r.Checked = r.Checked[:3] }), "only looked at [I1 I2 I3]"},
		"nobody paid":         {Run{}, goodSummary, []audit.Report{soldOut}, final(func(r *audit.Report) { r.Orders = nil }), "nobody paid"},
		"no refunds":          {Run{ExpectRefunds: true}, goodSummary, []audit.Report{soldOut}, final(func(r *audit.Report) { r.Coverage = nil }), "refunds were not tested"},
		"no audits":           {Run{}, goodSummary, []audit.Report{}, goodFinal, "nothing was measured"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "no audits" {
				// An empty chart cannot be drawn, so only the judgement is checked.
				var r Result
				r.compute(c.summary, c.timeline, c.final, nil)
				if !strings.Contains(strings.Join(r.Problems, "\n"), c.want) {
					t.Errorf("problems = %v", r.Problems)
				}
				return
			}
			if r := build(t, c.run, c.summary, c.timeline, c.final); !strings.Contains(strings.Join(r.Problems, "\n"), c.want) {
				t.Errorf("problems = %v, want %q", r.Problems, c.want)
			}
		})
	}
	if r := build(t, Run{ExpectOversold: true}, goodSummary, []audit.Report{sample(2, 0, 3)}, goodFinal); len(r.Problems) != 0 || r.PeakOversold != 3 {
		t.Errorf("expected overselling was reported as a problem: %+v", r)
	}
}
