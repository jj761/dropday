// Package bench runs experiments against the Compose stack, from the host.
package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dropday/internal/report"
)

const (
	adminURL    = "http://127.0.0.1:8405"
	auditorURL  = "http://127.0.0.1:8099"
	runsDir     = "results/runs"
	leadSeconds = 20 // from creating the sale to its opening, so the crowd can get ready
	settleLimit = 15 * time.Minute
)

// Options change how experiments run.
type Options struct {
	ScaleUsers float64
	AdminToken string
}

// Runner runs experiments one after the other.
type Runner struct {
	opts Options
	http *http.Client
}

// New returns a Runner.
func New(opts Options) *Runner {
	return &Runner{opts: opts, http: &http.Client{Timeout: 15 * time.Second}}
}

// Prepare builds the images and starts the stack with the experiment limits.
func (r *Runner) Prepare(ctx context.Context) error {
	if err := os.MkdirAll(runsDir, 0o750); err != nil {
		return err
	}
	if err := compose(ctx, "--profile", "tools", "build", "--quiet"); err != nil {
		return err
	}
	return compose(ctx, "up", "-d", "--wait", "--quiet-pull")
}

// Run carries out one experiment and returns its result and its folder.
func (r *Runner) Run(ctx context.Context, spec Spec) (report.Result, string, error) {
	var none report.Result
	started := time.Now().UTC()
	name := started.Format("20060102T150405Z") + "-" + spec.Name
	dir := filepath.Join(runsDir, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return none, "", err
	}
	info := report.Run{
		Experiment: spec.Name, Strategy: spec.Sale.Strategy, Units: spec.Sale.Units, ScaleUsers: r.opts.ScaleUsers,
		ExpectOversold: spec.Expect.Oversold, StartedAt: started,
		Commit: git(ctx, "rev-parse", "--short", "HEAD"), Dirty: git(ctx, "status", "--porcelain") != "",
		Host: fmt.Sprintf("%s/%s, %d CPUs", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()),
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), info); err != nil {
		return none, dir, err
	}

	sale := strings.ToLower(spec.Name)
	if err := r.createSale(ctx, sale, spec); err != nil {
		return none, dir, err
	}
	if err := r.call(ctx, "POST", auditorURL+"/watch", map[string]string{"sale": sale, "dir": name}, http.StatusNoContent); err != nil {
		return none, dir, err
	}
	users := max(1, int(float64(spec.Swarm.Users)*r.opts.ScaleUsers))
	step("%s: %d buyers for %d units", spec.Name, users, spec.Sale.Units)
	if err := compose(ctx, "run", "--rm", "-T", "swarm", "sale", "--sale", sale, "--users", strconv.Itoa(users),
		"--duration", strconv.Itoa(spec.Swarm.DurationSeconds)+"s", "--spike", fmt.Sprint(spec.Swarm.Spike),
		"--seed", strconv.FormatUint(spec.Swarm.Seed, 10), "--out", "/runs/"+name); err != nil {
		return none, dir, err
	}
	step("waiting for every hold to end")
	if err := r.settle(ctx, sale); err != nil {
		return none, dir, err
	}
	if err := r.call(ctx, "DELETE", auditorURL+"/watch/"+sale, nil, http.StatusNoContent); err != nil {
		return none, dir, err
	}
	// Exit code 3 means that the audit found violations. The report says whether those were expected.
	var exit *exec.ExitError
	err := compose(ctx, "exec", "-T", "auditor", "/app", "final", "--sale", sale, "--dir", name)
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) {
		return none, dir, err
	}
	res, err := report.Build(dir)
	return res, dir, err
}

// createSale replaces any earlier sale of the same name and tidies the tables, so that every run
// starts from the same state.
func (r *Runner) createSale(ctx context.Context, sale string, spec Spec) error {
	if err := r.call(ctx, "DELETE", adminURL+"/admin/sales/"+sale, nil, http.StatusOK, http.StatusNotFound); err != nil {
		return err
	}
	if err := compose(ctx, "exec", "-T", "postgres", "vacuumdb", "-U", "dd", "-d", "shop", "--analyze", "--quiet"); err != nil {
		return err
	}
	return r.call(ctx, "POST", adminURL+"/admin/sales", map[string]any{
		"id": sale, "name": "Northfield Runner '26", "total_units": spec.Sale.Units, "price_cents": spec.Sale.PriceCents,
		"strategy": spec.Sale.Strategy, "starts_in_seconds": leadSeconds,
		"reservation_ttl_seconds": spec.Sale.ReservationTTLSeconds, "payment_window_seconds": spec.Sale.PaymentWindowSeconds,
	}, http.StatusCreated)
}

// settle waits until no order is still open.
func (r *Runner) settle(ctx context.Context, sale string) error {
	ctx, cancel := context.WithTimeout(ctx, settleLimit)
	defer cancel()
	for {
		var stats map[string]struct {
			Orders map[string]int `json:"orders"`
		}
		if err := r.get(ctx, adminURL+"/admin/stats", &stats); err != nil {
			return err
		}
		open := stats[sale].Orders["reserved"] + stats[sale].Orders["payment_pending"] + stats[sale].Orders["refund_pending"]
		if open == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d orders were still open: %w", open, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *Runner) request(ctx context.Context, method, url string, body any) (*http.Response, error) {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.opts.AdminToken)
	return r.http.Do(req)
}

func (r *Runner) call(ctx context.Context, method, url string, body any, want ...int) error {
	resp, err := r.request(ctx, method, url, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	for _, code := range want {
		if resp.StatusCode == code {
			return nil
		}
	}
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
	return fmt.Errorf("%s %s: status %d: %s", method, url, resp.StatusCode, text)
}

func (r *Runner) get(ctx context.Context, url string, into any) error {
	resp, err := r.request(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

func compose(ctx context.Context, args ...string) error {
	all := append([]string{"compose", "-f", "deploy/compose/docker-compose.yml", "-f", "deploy/compose/docker-compose.bench.yml"}, args...)
	cmd := exec.CommandContext(ctx, "docker", all...) // #nosec G204 -- arguments come from our own experiment files
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		text := out.String()
		return fmt.Errorf("docker compose %s: %w\n%s", args[0], err, text[max(0, len(text)-2000):])
	}
	return nil
}

func git(ctx context.Context, args ...string) string {
	out, err := exec.CommandContext(ctx, "git", args...).Output() // #nosec G204 -- fixed arguments
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func writeJSON(file string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o600)
}

func step(format string, args ...any) {
	fmt.Printf("%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}
