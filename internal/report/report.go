// Package report turns the raw files of a run into numbers, a summary and a chart.
package report

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"dropday/internal/audit"
	"dropday/internal/lin"
	"dropday/internal/swarm"
)

// Run is what bench knows about a run.
type Run struct {
	Experiment            string  `json:"experiment"`
	Strategy              string  `json:"strategy"`
	Units                 int     `json:"units"`
	ScaleUsers            float64 `json:"scale_users"`
	ExpectOversold        bool    `json:"expect_oversold"`
	ExpectRefunds         bool    `json:"expect_refunds"`
	ExpectEveryPath       bool    `json:"expect_every_path"`
	ExpectSoldOut         bool    `json:"expect_sold_out"` // of the slower strategies this is a result, not a condition
	ExpectNotLinearizable bool    `json:"expect_not_linearizable"`
	// BusiestCPU is the share of its CPU limit that each service used during its busiest half minute.
	BusiestCPU      map[string]float64 `json:"busiest_cpu,omitempty"`
	OutOfMemory     []string           `json:"out_of_memory,omitempty"`
	DatabaseRetries int                `json:"database_retries"`
	Commit          string             `json:"commit"`
	Dirty           bool               `json:"dirty"` // the code had changes that were not committed
	StartedAt       time.Time          `json:"started_at"`
	Host            string             `json:"host"`
}

// Result is the outcome of one run.
type Result struct {
	Run
	Users             int               `json:"users"`
	PeakOversold      int               `json:"peak_oversold"`
	BadSamples        int               `json:"bad_samples"` // audits that found any violation
	Samples           int               `json:"samples"`
	Worst             []string          `json:"worst"` // examples from the worst audit
	FinalViolations   int               `json:"final_violations"`
	Final             []audit.Violation `json:"final"`   // what the final audit found
	During            []audit.Violation `json:"during"`  // the first violation of each kind during the sale
	Broken            []string          `json:"broken"`  // the violations of the final audit, with one example each
	Checked           []string          `json:"checked"` // invariants the final audit looked at
	Paid              int               `json:"paid"`
	DoubleCharged     int               `json:"double_charged"`
	Recovery          audit.Coverage    `json:"recovery"`
	OrdersCreated     int               `json:"orders_created"`
	SecondsToSellOut  float64           `json:"seconds_to_sell_out"`       // until no unit was free, 0 if never
	ReservesPerSecond float64           `json:"reserves_per_second"`       // until then
	EarlyReservesRate float64           `json:"early_reserves_per_second"` // in the first earlySeconds
	ReserveLatency    swarm.Latency     `json:"reserve_latency"`
	WonLatency        swarm.Latency     `json:"won_latency"`
	BusyShare         float64           `json:"busy_share"` // of all reserve requests
	UnknownShare      float64           `json:"unknown_share"`
	Lag               swarm.Latency     `json:"lag"`
	SendDelay         swarm.Latency     `json:"send_delay"`
	Outcomes          map[string]int    `json:"outcomes"`
	Lin               *lin.Verdict      `json:"lin,omitempty"`
	Problems          []string          `json:"problems"` // empty means the run is valid and passed
}

// tools carry the crowd to the shop. If one of them is the bottleneck, the run measures the tool.
var tools = []string{"haproxy", "swarm", "toxiproxy"}

const maxToolCPU = 0.85

// earlySeconds is a period that is the same for every run, so that a strategy which never sells out can
// be compared with one that does.
const earlySeconds = 30

// Build reads a run folder, writes result.json, report.md and units.png into it, and returns the result.
func Build(dir string) (Result, error) {
	var (
		res     Result
		summary swarm.Summary
		final   audit.Report
	)
	if err := errors.Join(readJSON(dir, "run.json", &res.Run), readJSON(dir, "summary.json", &summary),
		readJSON(dir, "audit_final.json", &final)); err != nil {
		return res, err
	}
	timeline, err := readTimeline(dir)
	if err != nil {
		return res, err
	}
	reserved, err := readReserved(dir)
	if err != nil {
		return res, err
	}
	res.compute(summary, timeline, final, reserved)
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return res, err
	}
	return res, errors.Join(
		os.WriteFile(filepath.Join(dir, "result.json"), append(raw, '\n'), 0o600),
		os.WriteFile(filepath.Join(dir, "report.md"), []byte(res.markdown()), 0o600),
		drawUnits(filepath.Join(dir, "units.png"), res, timeline),
	)
}

func (r *Result) compute(s swarm.Summary, timeline []audit.Report, final audit.Report, reserved map[int]int) {
	r.Users, r.OrdersCreated, r.Outcomes = s.Users, s.OrdersCreated, s.Outcomes
	r.Lag, r.SendDelay = s.Lag, s.SendDelay
	r.ReserveLatency, r.WonLatency = s.ReserveLatency, s.WonLatency
	r.Samples = len(timeline)
	for _, a := range timeline {
		if len(a.Violations) > 0 {
			r.BadSamples++
		}
		for _, v := range a.Violations {
			if !slices.ContainsFunc(r.During, func(old audit.Violation) bool { return old.Invariant == v.Invariant && old.Check == v.Check }) {
				r.During = append(r.During, v)
			}
		}
		if a.Oversold > r.PeakOversold {
			r.PeakOversold = a.Oversold
			r.Worst = a.Violations[0].Samples
		}
		if r.SecondsToSellOut == 0 && a.Units["available"] == 0 {
			r.SecondsToSellOut = a.At.Sub(a.StartsAt).Seconds()
		}
	}
	r.Final = final.Violations
	for _, v := range final.Violations {
		r.FinalViolations += v.Count
		r.Broken = append(r.Broken, fmt.Sprintf("%s, %s, %d times: %s", v.Invariant, v.Check, v.Count, strings.Join(v.Samples[:min(1, len(v.Samples))], "")))
	}
	r.Checked, r.Paid, r.DoubleCharged = final.Checked, final.Orders["paid"], final.DoubleCharged
	if final.Coverage != nil {
		r.Recovery = *final.Coverage
	}
	if r.SecondsToSellOut > 0 {
		n := 0
		for second, count := range reserved {
			if float64(second) < r.SecondsToSellOut {
				n += count
			}
		}
		r.ReservesPerSecond = float64(n) / r.SecondsToSellOut
	}
	for second, count := range reserved {
		if second >= 0 && second < earlySeconds {
			r.EarlyReservesRate += float64(count) / earlySeconds
		}
	}
	total := 0
	for outcome, n := range s.Outcomes {
		if strings.HasPrefix(outcome, "reserve:") {
			total += n
		}
	}
	if total > 0 {
		r.BusyShare = float64(s.Outcomes["reserve:busy"]) / float64(total)
		r.UnknownShare = float64(s.Outcomes["reserve:unknown"]) / float64(total)
	}
	r.judge(s, total)
}

func (r *Result) judge(s swarm.Summary, reserves int) {
	bad := func(format string, args ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, args...)) }
	r.Problems = []string{}
	if !s.Valid {
		bad("invalid run: buyers started late (p99 %.0f ms) or requests waited in the simulator (p99 %.0f ms); the limit is 100 ms",
			s.Lag.P99, s.SendDelay.P99)
	}
	for _, tool := range tools {
		if used := r.BusiestCPU[tool]; used > maxToolCPU {
			bad("invalid run: %s used %.0f %% of its CPU limit, so it may have slowed the sale down", tool, 100*used)
		}
	}
	if len(r.OutOfMemory) > 0 {
		bad("invalid run: out of memory: %v", r.OutOfMemory)
	}
	if r.Samples == 0 || reserves == 0 {
		bad("invalid run: nothing was measured")
	}
	if r.ExpectSoldOut && r.SecondsToSellOut == 0 {
		bad("the crowd never took every unit")
	}
	if r.ExpectOversold {
		if r.PeakOversold == 0 {
			bad("expected overselling, but there was none")
		}
		return // everything else is expected to be broken too
	}
	if r.BadSamples > 0 {
		bad("%d of %d audits during the sale found violations", r.BadSamples, r.Samples)
	}
	if r.FinalViolations > 0 {
		bad("the final audit found %d violations", r.FinalViolations)
	}
	if len(r.Checked) != 7 {
		bad("the final audit only looked at %v", r.Checked)
	}
	if r.Paid == 0 {
		bad("nobody paid")
	}
	if r.ExpectEveryPath {
		for _, row := range r.recovery() {
			if row.n == 0 {
				bad("%q was never needed, so it was not tested", row.name)
			}
		}
	}
	if r.ExpectRefunds && r.Recovery.Refunds == 0 {
		bad("no late payment had to be refunded, so refunds were not tested")
	}
}

func (r *Result) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s", r.Experiment, Table([]Result{*r}))
	if len(r.Problems) == 0 {
		b.WriteString("\nThe run is valid and gave the expected result.\n")
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "\n- PROBLEM: %s", p)
	}
	for _, v := range r.Broken {
		fmt.Fprintf(&b, "\n- Final audit: %s", v)
	}
	fmt.Fprintf(&b, "\nFinal audit of %s: %d violations, %d orders paid, %d charged twice.\n\n| Recovery path | Times needed |\n|---|---|\n",
		strings.Join(r.Checked, ", "), r.FinalViolations, r.Paid, r.DoubleCharged)
	for _, row := range r.recovery() {
		fmt.Fprintf(&b, "| %s | %d |\n", row.name, row.n)
	}
	if len(r.Worst) > 0 {
		b.WriteString("\nUnits sold more than once, from the worst audit:\n\n")
		for _, w := range r.Worst {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	fmt.Fprintf(&b, "\n![units over time](units.png)\n\nCommit %s%s, %s, user scale %g.\n", r.Commit,
		map[bool]string{true: " with uncommitted changes"}[r.Dirty], r.Host, r.ScaleUsers)
	return b.String()
}

type recoveryRow struct {
	name string
	n    int
}

func (r *Result) recovery() []recoveryRow {
	c := r.Recovery
	return []recoveryRow{
		{"Hold ran out", c.ExpiredHolds}, {"Order cancelled by the buyer", c.Cancellations},
		{"Repeated request answered from its key", c.Replays}, {"Buyer told that they already have an order", c.AlreadyHave},
		{"Request turned away as busy", c.BusyAnswers}, {"Duplicate webhook ignored", c.DuplicateWebhooks},
		{"Lost webhook made up for by asking", c.DroppedWebhooks}, {"Payment created, but its answer lost", c.AmbiguousCreates},
		{"Payment that was never created", c.CreatesNeverMade}, {"Payment cancelled at the deadline", c.DeadlineCancels},
		{"Unit released while the provider was silent", c.UnresolvedReleases}, {"Late payment refunded", c.Refunds},
		{"Duplicate mail ignored", c.DuplicateMails}, {"Message sent again", c.OutboxRetries},
		{"Database transaction run again", r.DatabaseRetries},
	}
}

// Table puts results side by side.
func Table(results []Result) string {
	var b strings.Builder
	b.WriteString("| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range results {
		soldOut, rate := "never", "-"
		if r.SecondsToSellOut > 0 {
			soldOut, rate = fmt.Sprintf("%.1f s", r.SecondsToSellOut), fmt.Sprintf("%.0f", r.ReservesPerSecond)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d of %d | %.0f | %s | %s | %.0f / %.0f ms | %.1f %% | %.1f %% |\n",
			r.Strategy, r.Users, r.Units, r.PeakOversold, r.BadSamples, r.Samples, r.EarlyReservesRate, soldOut, rate,
			r.WonLatency.P50, r.WonLatency.P99, 100*r.BusyShare, 100*r.UnknownShare)
	}
	return b.String()
}

// BuildLin writes the report of an order-checker run.
func BuildLin(dir string, run Run) (Result, error) {
	res := Result{Run: run, Problems: []string{}, Lin: &lin.Verdict{}}
	var s swarm.Summary
	if err := errors.Join(readJSON(dir, "lin.json", res.Lin), readJSON(dir, "summary.json", &s)); err != nil {
		return res, err
	}
	res.Users, res.OrdersCreated, res.Outcomes = s.Users, s.OrdersCreated, s.Outcomes
	v := res.Lin
	verdict := "**linearizable**: one order of all requests explains every answer"
	switch {
	case !v.Finished:
		verdict = "unknown: the search took too long"
		res.Problems = append(res.Problems, "the order check did not finish, so it says nothing")
	case !v.Linearizable:
		verdict = "**not linearizable**: no order of the requests explains the answers (see lin.html)"
	}
	if v.Finished && v.Linearizable == run.ExpectNotLinearizable {
		res.Problems = append(res.Problems, fmt.Sprintf("linearizable = %v was not expected", v.Linearizable))
	}
	if s.OrdersCreated == 0 {
		res.Problems = append(res.Problems, "nobody got a unit, so there was nothing to check")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s, %d buyers, %d units: %s.\n\n", run.Experiment, run.Strategy, res.Users, run.Units, verdict)
	for _, p := range res.Problems {
		fmt.Fprintf(&b, "- PROBLEM: %s\n", p)
	}
	fmt.Fprintf(&b, "\n| Requests | Count |\n|---|---|\n| Sent | %d |\n| Checked, with repeats counted once | %d |\n| Told \"nothing free right now\", which promises nothing | %d |\n"+
		"| Never got a firm answer, but the database shows that they happened | %d |\n| Never got a firm answer (only a hint, \"busy\" or silence), and had no effect | %d |\n\nThe search took %.1f s. Commit %s%s.\n",
		v.Requests, v.Operations, v.NoClaim, v.Resolved, v.NoEffect, v.Seconds, run.Commit, map[bool]string{true: " with uncommitted changes"}[run.Dirty])
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return res, err
	}
	return res, errors.Join(
		os.WriteFile(filepath.Join(dir, "result.json"), append(raw, '\n'), 0o600),
		os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o600),
	)
}

// Load reads the result.json of a finished run.
func Load(dir string) (Result, error) {
	var r Result
	return r, readJSON(dir, "result.json", &r)
}

func readJSON(dir, name string, into any) error {
	raw, err := os.ReadFile(filepath.Join(filepath.Clean(dir), name)) // #nosec G304 -- the operator names the folder
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Oversold reads the audits of a run: the most units sold more than once, and how many audits found any
// violation at all.
func Oversold(dir string) (peak, bad, audits int, err error) {
	timeline, err := readTimeline(dir)
	for _, a := range timeline {
		peak = max(peak, a.Oversold)
		if len(a.Violations) > 0 {
			bad++
		}
	}
	return peak, bad, len(timeline), err
}

func readTimeline(dir string) ([]audit.Report, error) {
	f, err := os.Open(filepath.Join(filepath.Clean(dir), "audit_timeline.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []audit.Report
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var r audit.Report
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("timeline: %w", err)
		}
		out = append(out, r)
	}
	return out, lines.Err()
}

// readReserved returns the number of successful reserves in each second.
func readReserved(dir string) (map[int]int, error) {
	f, err := os.Open(filepath.Join(filepath.Clean(dir), "timeseries.csv"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, errors.Join(errors.New("timeseries.csv is unreadable or empty"), err)
	}
	column := -1
	for i, name := range rows[0] {
		if name == "reserved" {
			column = i
		}
	}
	if column < 0 {
		return nil, errors.New("timeseries.csv has no reserved column")
	}
	out := map[int]int{}
	for _, row := range rows[1:] {
		second, err1 := strconv.Atoi(row[0])
		n, err2 := strconv.Atoi(row[column])
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		out[second] = n
	}
	return out, nil
}
