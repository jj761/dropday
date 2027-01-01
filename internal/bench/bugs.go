package bench

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"dropday/internal/audit"
	"dropday/internal/report"
)

// A shop with a bug may never settle, for example because it refuses the same webhook forever. The
// audit then looks at whatever state it is in. The control run shows that a correct shop settles in time.
const (
	bugSettleLimit = 60 * time.Second
	bugGrace       = 25 * time.Second // for the reconciler to hear about payments whose webhook was lost
)

type caught struct {
	bug      Bug
	found    map[string]string // invariant -> first violation
	problem  string
	duration time.Duration
}

// RunBugs switches on one planted bug after the other and checks that the auditor notices each.
func (r *Runner) RunBugs(ctx context.Context, spec Spec) (dir string, problems []string, err error) {
	dir = filepath.Join(runsDir, time.Now().UTC().Format("20060102T150405Z")+"-"+spec.Name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", nil, err
	}
	defer func() {
		// Whatever happened, do not leave a broken shop behind.
		err = errors.Join(err, useBug(context.WithoutCancel(ctx), noBug))
	}()
	// A series that was stopped halfway leaves a broken sale behind, whose orders would keep the jobs busy.
	for _, bug := range spec.Bugs {
		if err := r.deleteSale(ctx, saleName(spec.Name+"-"+bug.Name)); err != nil {
			return dir, problems, err
		}
	}
	var all []caught
	for _, bug := range spec.Bugs {
		started := time.Now()
		if err := useBug(ctx, bug.Name); err != nil {
			return dir, problems, err
		}
		c := caught{bug: bug}
		if bug.Lin != "" {
			c.found, err = r.bugInOrder(ctx, spec, bug)
		} else {
			c.found, err = r.bugInSale(ctx, spec, bug)
		}
		if err != nil {
			return dir, problems, fmt.Errorf("%s: %w", bug.Name, err)
		}
		hit := slices.ContainsFunc(bug.CaughtBy, func(i string) bool { return c.found[i] != "" })
		switch {
		case bug.Name == noBug && len(c.found) > 0:
			c.problem = "the checkers reported a problem in a correct shop"
		case bug.Name != noBug && !hit:
			c.problem = "not caught by " + strings.Join(bug.CaughtBy, " or ")
		}
		if c.problem != "" {
			problems = append(problems, bug.Name+": "+c.problem)
		}
		c.duration = time.Since(started)
		step("bug %s: found by %v %s", bug.Name, slices.Sorted(maps.Keys(c.found)), c.problem)
		all = append(all, c)
		if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(bugTable(ctx, all)), 0o600); err != nil {
			return dir, problems, err
		}
	}
	out := report.Bugs{Commit: git(ctx, "rev-parse", "--short", "HEAD"), Dirty: git(ctx, "status", "--porcelain") != "", Failed: problems}
	for _, c := range all {
		out.Rows = append(out.Rows, report.BugRow{Name: c.bug.Name, CaughtBy: c.bug.CaughtBy, NoticedBy: slices.Sorted(maps.Keys(c.found))})
	}
	return dir, problems, writeJSON(filepath.Join(dir, "bugs.json"), out)
}

// useBug starts the shop and the workers again with a bug, or without any.
func useBug(ctx context.Context, name string) error {
	if name == noBug {
		name = ""
	}
	if err := os.Setenv(bugVariable, name); err != nil {
		return err
	}
	return compose(ctx, "up", "-d", "--wait", "shop", "worker", "haproxy")
}

func (r *Runner) bugInOrder(ctx context.Context, spec Spec, bug Bug) (map[string]string, error) {
	specs, err := Find("experiments", bug.Lin)
	if err != nil {
		return nil, err
	}
	lin := specs[0]
	lin.Name = spec.Name + "-" + bug.Name
	res, _, err := r.Run(ctx, lin)
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	if res.Lin.Finished && !res.Lin.Linearizable {
		found["I8"] = cmp.Or(res.Lin.Why, "no order of the requests explains the answers")
	}
	return found, nil
}

func (r *Runner) bugInSale(ctx context.Context, spec Spec, bug Bug) (map[string]string, error) {
	spec.Name += "-" + bug.Name
	settings := maps.Clone(spec.Payfake)
	maps.Copy(settings, bug.Payfake)
	spec.Payfake = settings
	spec.Actions = append(slices.Clone(spec.Actions), bug.Actions...)
	if bug.HoldSeconds > 0 {
		spec.Sale.ReservationTTLSeconds = bug.HoldSeconds
	}
	spec.settle = r.settleBroken
	res, _, err := r.Run(ctx, spec)
	// Its orders may be stuck, and would then keep the next shop from settling.
	err = errors.Join(err, r.deleteSale(ctx, saleName(spec.Name)))
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	note := func(violations []audit.Violation) {
		for _, v := range violations {
			if _, ok := found[v.Invariant]; !ok && len(v.Samples) > 0 {
				found[v.Invariant] = v.Samples[0]
			}
		}
	}
	note(res.Final)
	note(res.During)
	return found, nil
}

// settleBroken waits until everything except payments that nobody has heard of is done, but not forever.
func (r *Runner) settleBroken(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, bugSettleLimit)
	defer cancel()
	started := time.Now()
	for {
		left, err := r.backlog(limited)
		if err == nil && left.Orders+left.Messages+left.Webhooks == 0 && time.Since(started) > bugGrace {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limited.Done():
			step("not settled after %s: %+v", bugSettleLimit, left)
			return nil
		case <-time.After(2 * time.Second):
		}
	}
}

func bugTable(ctx context.Context, all []caught) string {
	var b strings.Builder
	b.WriteString("# X6: are the checkers able to fail?\n\n| Planted bug | Must be noticed by | Noticed by | Example |\n|---|---|---|---|\n")
	for _, c := range all {
		by := slices.Sorted(maps.Keys(c.found))
		example := "-"
		for _, i := range append(slices.Clone(c.bug.CaughtBy), by...) {
			if s := c.found[i]; s != "" {
				example = i + ": " + strings.ReplaceAll(s, "|", "/")
				break
			}
		}
		if c.problem != "" {
			example = "PROBLEM: " + c.problem + ". " + example
		}
		must, noticed := strings.Join(c.bug.CaughtBy, " or "), strings.Join(by, ", ")
		if must == "" {
			must = "nobody"
		}
		if noticed == "" {
			noticed = "nobody"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.bug.Name, must, noticed, example)
	}
	fmt.Fprintf(&b, "\nCommit %s.\n", git(ctx, "rev-parse", "--short", "HEAD"))
	return b.String()
}
