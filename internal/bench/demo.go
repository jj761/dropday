package bench

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"dropday/internal/report"
)

var demoStrategies = []string{"naive", "unit_rows"}

// Demo runs the same crowd against a naive and a correct shop at the same time, to watch on the
// dashboard. Both share one database, so it says nothing about speed.
func (r *Runner) Demo(ctx context.Context, spec Spec) error {
	users := max(1, int(float64(spec.Swarm.Users)*r.opts.ScaleUsers))
	stamp := time.Now().UTC().Format("20060102T150405Z")
	sales, names := make([]string, len(demoStrategies)), make([]string, len(demoStrategies))
	for i, strategy := range demoStrategies {
		sales[i] = spec.Name + "-" + strings.ReplaceAll(strategy, "_", "-")
		names[i] = stamp + "-" + sales[i]
		if err := os.MkdirAll(filepath.Join(runsDir, names[i]), 0o750); err != nil {
			return err
		}
		if err := errors.Join(
			r.call(ctx, "DELETE", auditorURL+"/watch/"+sales[i], nil, http.StatusNoContent),
			r.deleteSale(ctx, sales[i]),
		); err != nil {
			return err
		}
	}
	if err := errors.Join(r.call(ctx, "POST", payfakeURL+"/admin/reset", nil, http.StatusOK), r.call(ctx, "POST", mailURL+"/admin/reset", nil, http.StatusOK)); err != nil {
		return err
	}
	for i, strategy := range demoStrategies {
		one := spec
		one.Sale.Strategy = strategy
		if err := errors.Join(
			r.openSale(ctx, sales[i], one),
			r.call(ctx, "POST", auditorURL+"/watch", map[string]string{"sale": sales[i], "dir": names[i]}, http.StatusNoContent),
		); err != nil {
			return err
		}
	}
	step("open %s in a browser; both sales open in %d s", auditorURL, leadSeconds)

	errs := make([]error, len(sales))
	var wg sync.WaitGroup
	for i, sale := range sales {
		wg.Go(func() {
			// The same seed gives both the same crowd. The user numbers differ, because a buyer's request
			// keys count for the whole shop and not for one sale.
			errs[i] = compose(ctx, "run", "--rm", "-T", "swarm-demo", "sale", "--sale", sale, "--users", strconv.Itoa(users),
				"--user-offset", strconv.Itoa(i*users), "--duration", strconv.Itoa(spec.Swarm.DurationSeconds)+"s",
				"--spike", fmt.Sprint(spec.Swarm.Spike), "--seed", strconv.FormatUint(spec.Swarm.Seed, 10),
				"--live-url", liveURL, "--out", "/runs/"+names[i])
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for i, strategy := range demoStrategies {
		peak, bad, audits, err := report.Oversold(filepath.Join(runsDir, names[i]))
		if err != nil {
			return err
		}
		fmt.Printf("%-10s at most %d units sold more than once; %d of %d audits found violations\n", strategy, peak, bad, audits)
		switch {
		case audits == 0:
			errs = append(errs, fmt.Errorf("%s was never audited", strategy))
		case strategy == "naive" && peak == 0:
			errs = append(errs, errors.New("naive did not oversell this time, so there was nothing to see"))
		case strategy != "naive" && bad > 0:
			errs = append(errs, fmt.Errorf("%s broke an invariant", strategy))
		}
	}
	fmt.Println("The dashboard stays up at", auditorURL)
	return errors.Join(errs...)
}
