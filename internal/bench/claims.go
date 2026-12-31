package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"dropday/internal/report"
	"dropday/internal/swarm"
)

// Variant is one line in the contention chart.
type Variant struct {
	Name        string `yaml:"name"`
	Strategy    string `yaml:"strategy"`
	FixedOffset bool   `yaml:"fixed_offset"` // every search starts at unit 1 instead of a random one
}

const (
	offsetVariable = "DD_UNIT_OFFSET"
	claimWarmUp    = 3 * time.Second
)

// Claims measures how many reservations per second each variant manages with more and more workers.
func (r *Runner) Claims(ctx context.Context, spec Spec) (dir string, problems []string, err error) {
	dir = filepath.Join(runsDir, time.Now().UTC().Format("20060102T150405Z")+"-"+spec.Name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", nil, err
	}
	defer func() { err = errors.Join(err, useOffset(context.WithoutCancel(ctx), false)) }()
	limits, err := cpuLimits(benchCompose)
	if err != nil {
		return dir, nil, err
	}
	res := report.Claims{Commit: git(ctx, "rev-parse", "--short", "HEAD"), Dirty: git(ctx, "status", "--porcelain") != "", Units: spec.Sale.Units}
	started := time.Now()
	sampling, stop := context.WithCancel(ctx)
	defer stop()
	samples := make(chan []usage, 1)
	go func() { samples <- sampleUsage(sampling, started) }()
	for _, v := range spec.Claims.Variants {
		if err := useOffset(ctx, v.FixedOffset); err != nil {
			return dir, nil, err
		}
		line := report.ClaimLine{Name: v.Name}
		sale := "x2"
		one := spec
		one.Sale.Strategy = v.Strategy
		if err := r.createSale(ctx, sale, one); err != nil {
			return dir, nil, err
		}
		select {
		case <-ctx.Done():
			return dir, nil, ctx.Err()
		case <-time.After((leadSeconds + 1) * time.Second):
		}
		for _, workers := range spec.Claims.Workers {
			out, err := composeOutput(ctx, "run", "--rm", "-T", "swarm", "claimbench", "--sale", sale, "--workers", strconv.Itoa(workers),
				"--warm-up", claimWarmUp.String(), "--duration", (time.Duration(spec.Claims.Seconds) * time.Second).String())
			if err != nil {
				return dir, nil, err
			}
			var result swarm.ClaimResult
			if err := json.Unmarshal(out, &result); err != nil {
				return dir, nil, fmt.Errorf("claimbench: %w: %s", err, out)
			}
			step("%s, %d workers: %.0f reserves/s, p99 %.0f ms, %d refused", v.Name, workers, result.PerSecond, result.Latency.P99, result.Refused)
			line.Results = append(line.Results, result)
		}
		if err := r.deleteSale(ctx, sale); err != nil {
			return dir, nil, err
		}
		res.Lines = append(res.Lines, line)
	}
	stop()
	used := <-samples
	res.BusiestCPU = busiest(used, limits)
	return dir, res.Problems(), errors.Join(writeUsage(filepath.Join(dir, "docker_stats.csv"), used), res.Write(dir))
}

func useOffset(ctx context.Context, fixed bool) error {
	value := ""
	if fixed {
		value = "off"
	}
	if err := os.Setenv(offsetVariable, value); err != nil {
		return err
	}
	return compose(ctx, "up", "-d", "--wait", "shop", "worker", "haproxy")
}

// composeOutput returns what a command printed, without its log lines.
func composeOutput(ctx context.Context, args ...string) ([]byte, error) {
	cmd := composeCommand(ctx, args...)
	var out, logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &logs
	if err := cmd.Run(); err != nil {
		text := logs.String()
		return nil, fmt.Errorf("docker compose %s: %w\n%s", args[0], err, text[max(0, len(text)-2000):])
	}
	return out.Bytes(), nil
}
