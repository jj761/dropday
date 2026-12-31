package report

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Bugs is the outcome of the experiment with planted bugs.
type Bugs struct {
	Commit string   `json:"commit"`
	Dirty  bool     `json:"dirty"`
	Failed []string `json:"problems"` // empty means that every bug was noticed and the correct shop was not accused
	Rows   []BugRow `json:"bugs"`
}

// BugRow is one planted bug.
type BugRow struct {
	Name      string   `json:"name"`
	CaughtBy  []string `json:"caught_by"`  // one of these had to notice it
	NoticedBy []string `json:"noticed_by"` // these did
}

const (
	tablesBegin = "<!-- results:begin, written by `task report:final` -->\n"
	tablesEnd   = "<!-- results:end -->"
)

// saleRuns is the order in which sales appear in the results.
var saleRuns = []string{"X1-naive", "X1-single_row", "X1-unit_rows", "X3", "X4"}

// tables describes the promoted runs in outDir. Experiments without a valid run are named as missing.
func tables(outDir string) (string, error) {
	var b strings.Builder
	var missing []string
	has := func(name, file string, into any) (bool, error) {
		err := readJSON(filepath.Join(outDir, name), file, into)
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, name)
			return false, nil
		}
		return err == nil, err
	}

	b.WriteString("| Sale | Buyers | Units | Paid | Most units oversold at once | Charged twice | Broken invariants at the end | Reserves/s in the first 30 s | Successful reserve p50 / p99 |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, name := range saleRuns {
		var r Result
		ok, err := has(name, "result.json", &r)
		if err != nil {
			return "", err
		}
		if ok {
			fmt.Fprintf(&b, "| %s (%s) | %d | %d | %d | %d | %d | %d | %.0f | %.0f / %.0f ms |\n", name, r.Strategy, r.Users, r.Units, r.Paid,
				r.PeakOversold, r.DoubleCharged, r.FinalViolations, r.EarlyReservesRate, r.WonLatency.P50, r.WonLatency.P99)
		}
	}

	b.WriteString("\n| Order check | Requests checked | Linearizable |\n|---|---|---|\n")
	for _, name := range []string{"X5-unit_rows", "X5-naive"} {
		var r Result
		ok, err := has(name, "result.json", &r)
		if err != nil {
			return "", err
		}
		if ok && r.Lin != nil {
			fmt.Fprintf(&b, "| %s | %d | %s |\n", name, r.Lin.Operations, map[bool]string{true: "yes", false: "no, as expected"}[r.Lin.Linearizable])
		}
	}

	var claims Claims
	ok, err := has("X2", "claims.json", &claims)
	if err != nil {
		return "", err
	}
	if ok {
		b.WriteString("\n| Contention (X2) | Workers | Reserves/s | p99 |\n|---|---|---|---|\n")
		for _, l := range claims.Lines {
			for _, r := range l.Results {
				fmt.Fprintf(&b, "| %s | %d | %.0f | %.0f ms |\n", l.Name, r.Workers, r.PerSecond, r.Latency.P99)
			}
		}
	}

	var bugs Bugs
	if ok, err = has("X6", "bugs.json", &bugs); err != nil {
		return "", err
	}
	if ok {
		b.WriteString("\n| Planted bug (X6) | Noticed by |\n|---|---|\n")
		for _, r := range bugs.Rows {
			by := strings.Join(r.NoticedBy, ", ")
			if by == "" {
				by = "nobody, as it should be"
			}
			fmt.Fprintf(&b, "| %s | %s |\n", r.Name, by)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(&b, "\nNo valid run yet: %s.\n", strings.Join(missing, ", "))
	}
	return b.String(), nil
}

// updateReadme puts the tables between the two markers in a file. A file without markers is left alone.
func updateReadme(file, text string) error {
	raw, err := os.ReadFile(filepath.Clean(file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	before, rest, ok := bytes.Cut(raw, []byte(tablesBegin))
	_, after, closed := bytes.Cut(rest, []byte(tablesEnd))
	if !ok || !closed {
		return nil
	}
	return os.WriteFile(filepath.Clean(file), []byte(string(before)+tablesBegin+"\n"+text+"\n"+tablesEnd+string(after)), 0o600) // #nosec G703 -- the caller names our own readme
}
