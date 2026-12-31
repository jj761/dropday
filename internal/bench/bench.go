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
	adminURL      = "http://127.0.0.1:8405"
	auditorURL    = "http://127.0.0.1:8099"
	payfakeURL    = "http://127.0.0.1:9190"
	mailURL       = "http://127.0.0.1:9191"
	toxiproxyURL  = "http://127.0.0.1:8474"
	prometheusURL = "http://127.0.0.1:9090"
	liveURL       = "http://auditor:8099" // the auditor, as the simulator sees it
	runsDir       = "results/runs"
	leadSeconds   = 30 // from creating the sale to its opening, so the crowd can get ready
	settleLimit   = 15 * time.Minute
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
	return &Runner{opts: opts, http: &http.Client{Timeout: 70 * time.Second}}
}

// The variables that Compose passes on to the shop.
const (
	bugVariable = "DD_BUG"
)

// Prepare builds the images and starts the stack with the experiment limits.
func (r *Runner) Prepare(ctx context.Context) error {
	if err := os.MkdirAll(runsDir, 0o750); err != nil {
		return err
	}
	if err := compose(ctx, "--profile", "tools", "build", "--quiet"); err != nil {
		return err
	}
	if err := compose(ctx, "up", "-d", "--wait", "--quiet-pull"); err != nil {
		return err
	}
	// An experiment that was cut off may have left the network slow.
	return r.call(ctx, "POST", toxiproxyURL+"/reset", nil, http.StatusNoContent)
}

// saleName is the sale that an experiment creates.
func saleName(experiment string) string { return strings.ToLower(experiment) }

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
		ExpectOversold: spec.Expect.Oversold, ExpectRefunds: spec.Expect.Refunds, ExpectEveryPath: spec.Expect.EveryPath, ExpectSoldOut: spec.Expect.SoldOut, ExpectNotLinearizable: spec.Expect.NotLinearizable, StartedAt: started,
		Commit: git(ctx, "rev-parse", "--short", "HEAD"), Dirty: git(ctx, "status", "--porcelain") != "",
		Host: fmt.Sprintf("%s/%s, %d CPUs", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()),
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), info); err != nil {
		return none, dir, err
	}

	sale := saleName(spec.Name)
	if err := r.createSale(ctx, sale, spec); err != nil {
		return none, dir, err
	}
	opens := time.Now().Add(leadSeconds * time.Second)
	if err := r.call(ctx, "POST", auditorURL+"/watch", map[string]string{"sale": sale, "dir": name}, http.StatusNoContent); err != nil {
		return none, dir, err
	}
	users := max(1, int(float64(spec.Swarm.Users)*r.opts.ScaleUsers))
	step("%s: %d buyers for %d units", spec.Name, users, spec.Sale.Units)
	plan, err := schedule(spec.Actions)
	if err != nil {
		return none, dir, err
	}
	trouble, broken := r.newChaos(spec.Swarm.Seed), make(chan error, 1)
	go func() { broken <- trouble.run(ctx, opens, plan) }()
	sampling, stopSampling := context.WithCancel(ctx)
	defer stopSampling()
	samples := make(chan []usage, 1)
	go func() { samples <- sampleUsage(sampling, opens) }()
	if err := compose(ctx, "run", "--rm", "-T", "swarm", spec.Kind, "--sale", sale, "--hurry", fmt.Sprint(spec.Swarm.Hurry), "--users", strconv.Itoa(users),
		"--duration", strconv.Itoa(spec.Swarm.DurationSeconds)+"s", "--spike", fmt.Sprint(spec.Swarm.Spike),
		"--seed", strconv.FormatUint(spec.Swarm.Seed, 10), "--live-url", liveURL, "--out", "/runs/"+name); err != nil {
		return none, dir, err
	}
	if err := errors.Join(<-broken, trouble.repair(ctx)); err != nil {
		return none, dir, err
	}
	stopSampling()
	used := <-samples
	if spec.Kind == KindLin {
		return r.checkOrder(ctx, info, sale, name, dir, trouble.log)
	}
	step("waiting for every hold, payment and refund to end")
	settle := r.settle
	if spec.settle != nil {
		settle = spec.settle
	}
	if err := errors.Join(r.call(ctx, "POST", mailURL+"/admin/faults", map[string]any{}, http.StatusOK), settle(ctx)); err != nil {
		return none, dir, err
	}
	if err := r.call(ctx, "DELETE", auditorURL+"/watch/"+sale, nil, http.StatusNoContent); err != nil {
		return none, dir, err
	}
	if err := auditor(ctx, "final", "--sale", sale, "--dir", name); err != nil {
		return none, dir, err
	}
	if err := r.addMeasurements(ctx, &info, dir, opens, used, trouble.log); err != nil {
		return none, dir, err
	}
	res, err := report.Build(dir)
	return res, dir, err
}

// auditor runs a check. That it found violations is not an error here: the report says whether they
// were expected.
func auditor(ctx context.Context, args ...string) error {
	return found(compose(ctx, append([]string{"exec", "-T", "auditor", "/app"}, args...)...))
}

// found treats exit code 3 as success: the auditor did its work and found violations.
func found(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return nil
	}
	return err
}

// checkOrder ends an order-checker experiment. There are no payments to settle, and the holds last
// longer than the experiment.
func (r *Runner) checkOrder(ctx context.Context, info report.Run, sale, name, dir string, log []happened) (report.Result, string, error) {
	step("looking for an order of all requests that explains every answer")
	if err := errors.Join(
		r.call(ctx, "DELETE", auditorURL+"/watch/"+sale, nil, http.StatusNoContent),
		writeEvents(filepath.Join(dir, "events.csv"), log),
		found(compose(ctx, "run", "--rm", "-T", "checker", "lin", "--sale", sale, "--dir", name)),
		r.deleteSale(ctx, sale), // or its long holds would keep the next experiment from settling
	); err != nil {
		return report.Result{}, dir, err
	}
	res, err := report.BuildLin(dir, info)
	return res, dir, err
}

// addMeasurements stores what the containers used and what Prometheus saw, and adds the part that
// decides whether the run is valid to run.json.
func (r *Runner) addMeasurements(ctx context.Context, info *report.Run, dir string, opens time.Time, used []usage, log []happened) error {
	limits, err := cpuLimits(benchCompose)
	if err != nil {
		return err
	}
	from, to := opens.Add(-leadSeconds*time.Second), time.Now()
	info.BusiestCPU = busiest(used, limits)
	if info.OutOfMemory, err = outOfMemory(ctx); err != nil {
		return err
	}
	if info.DatabaseRetries, err = r.databaseRetries(ctx, from, to); err != nil {
		return err
	}
	return errors.Join(
		r.exportSeries(ctx, dir, from, to),
		writeUsage(filepath.Join(dir, "docker_stats.csv"), used),
		writeEvents(filepath.Join(dir, "events.csv"), log),
		writeJSON(filepath.Join(dir, "run.json"), info),
	)
}

func (r *Runner) deleteSale(ctx context.Context, sale string) error {
	return r.call(ctx, "DELETE", adminURL+"/admin/sales/"+sale, nil, http.StatusOK, http.StatusNotFound)
}

// createSale replaces any earlier sale of the same name and tidies the tables, so that every run
// starts from the same state.
func (r *Runner) createSale(ctx context.Context, sale string, spec Spec) error {
	for _, url := range []string{payfakeURL, mailURL} {
		if err := r.call(ctx, "POST", url+"/admin/reset", nil, http.StatusOK); err != nil {
			return err
		}
	}
	if err := r.deleteSale(ctx, sale); err != nil {
		return err
	}
	if err := compose(ctx, "exec", "-T", "postgres", "vacuumdb", "-U", "dd", "-d", "shop", "--analyze", "--quiet"); err != nil {
		return err
	}
	if len(spec.Payfake) > 0 {
		if err := r.call(ctx, "POST", payfakeURL+"/admin/faults", spec.Payfake, http.StatusOK); err != nil {
			return err
		}
	}
	if len(spec.Mail) > 0 {
		if err := r.call(ctx, "POST", mailURL+"/admin/faults", spec.Mail, http.StatusOK); err != nil {
			return err
		}
	}
	return r.openSale(ctx, sale, spec)
}

// openSale creates a sale that opens in leadSeconds.
func (r *Runner) openSale(ctx context.Context, sale string, spec Spec) error {
	return r.call(ctx, "POST", adminURL+"/admin/sales", map[string]any{
		"id": sale, "name": "Northfield Runner '26", "total_units": spec.Sale.Units, "price_cents": spec.Sale.PriceCents,
		"strategy": spec.Sale.Strategy, "starts_in_seconds": leadSeconds,
		"reservation_ttl_seconds": spec.Sale.ReservationTTLSeconds, "payment_window_seconds": spec.Sale.PaymentWindowSeconds,
	}, http.StatusCreated)
}

type backlog struct{ Orders, Payments, Messages, Webhooks int }

// backlog says how much is left to do. A replica that has just been started may not answer yet, so an
// error only means "ask again".
func (r *Runner) backlog(ctx context.Context) (backlog, error) {
	var (
		shop     map[string]int
		provider struct {
			PendingWebhooks int `json:"pending_webhooks"`
		}
	)
	err := errors.Join(r.get(ctx, adminURL+"/admin/backlog", &shop), r.get(ctx, payfakeURL+"/admin/stats", &provider))
	return backlog{shop["open_orders"], shop["open_payments"], shop["outbox"], provider.PendingWebhooks}, err
}

// settle waits until nothing is left to do anywhere.
func (r *Runner) settle(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, settleLimit)
	defer cancel()
	for {
		left, err := r.backlog(ctx)
		if err == nil && left == (backlog{}) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the sale did not settle: %+v: %w", left, errors.Join(err, ctx.Err()))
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

func composeCommand(ctx context.Context, args ...string) *exec.Cmd {
	all := append([]string{"compose", "-f", "deploy/compose/docker-compose.yml", "-f", "deploy/compose/docker-compose.bench.yml"}, args...)
	return exec.CommandContext(ctx, "docker", all...) // #nosec G204 -- arguments come from our own experiment files
}

func compose(ctx context.Context, args ...string) error {
	cmd := composeCommand(ctx, args...)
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
