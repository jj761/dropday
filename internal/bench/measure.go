package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	project      = "dropday"
	benchCompose = "deploy/compose/docker-compose.bench.yml"
	sampleEvery  = 5 * time.Second
	// busyWindow is how many samples in a row must be high before a container counts as overloaded.
	busyWindow = 6
)

type usage struct {
	at      float64 // seconds after the opening
	service string
	name    string
	cores   float64
	memory  string
}

// sampleUsage writes down what every container uses until ctx ends.
func sampleUsage(ctx context.Context, opens time.Time) []usage {
	var all []usage
	ticker := time.NewTicker(sampleEvery)
	defer ticker.Stop()
	for {
		out, err := exec.CommandContext(ctx, "docker", "stats", "--no-stream", "--format", "{{json .}}").Output()
		if err != nil && ctx.Err() == nil {
			slog.Warn("container usage not sampled", "err", err) // happens when a container dies in the middle of it
		}
		all = append(all, parseUsage(out, time.Since(opens).Seconds())...)
		select {
		case <-ctx.Done():
			return all
		case <-ticker.C:
		}
	}
}

func parseUsage(out []byte, at float64) []usage {
	var found []usage
	for lines := bufio.NewScanner(bytes.NewReader(out)); lines.Scan(); {
		var row struct{ Name, CPUPerc, MemUsage string }
		if json.Unmarshal(lines.Bytes(), &row) != nil {
			continue
		}
		rest, ours := strings.CutPrefix(row.Name, project+"-")
		percent, err := strconv.ParseFloat(strings.TrimSuffix(row.CPUPerc, "%"), 64)
		if !ours || err != nil {
			continue
		}
		service, _, _ := strings.Cut(rest, "-")
		found = append(found, usage{at, service, row.Name, percent / 100, row.MemUsage})
	}
	return found
}

// busiest returns, for each service, the highest share of its CPU limit that one container used over
// a whole window. A tool that ran out of CPU would slow the sale down and make the numbers meaningless.
func busiest(all []usage, limits map[string]float64) map[string]float64 {
	byName := map[string][]usage{}
	for _, u := range all {
		byName[u.name] = append(byName[u.name], u)
	}
	out := map[string]float64{}
	for _, us := range byName {
		limit := limits[us[0].service]
		if limit == 0 {
			continue
		}
		sum := 0.0
		for i, u := range us {
			sum += u.cores
			if i >= busyWindow {
				sum -= us[i-busyWindow].cores
			}
			if i >= busyWindow-1 {
				out[u.service] = max(out[u.service], sum/busyWindow/limit)
			}
		}
	}
	return out
}

func cpuLimits(file string) (map[string]float64, error) {
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, err
	}
	var compose struct {
		Services map[string]struct {
			CPUs float64 `yaml:"cpus"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for name, s := range compose.Services {
		out[name] = s.CPUs
	}
	return out, nil
}

// outOfMemory lists the containers that the kernel stopped for using too much memory.
func outOfMemory(ctx context.Context) ([]string, error) {
	ids, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=com.docker.compose.project="+project).Output()
	if err != nil {
		return nil, err
	}
	args := append([]string{"inspect", "--format", "{{if .State.OOMKilled}}{{.Name}}{{end}}"}, strings.Fields(string(ids))...)
	out, err := exec.CommandContext(ctx, "docker", args...).Output() // #nosec G204 -- container ids from docker itself
	return strings.Fields(string(out)), err
}

// series are the measurements that are kept from Prometheus, one point per second.
var series = map[string]string{
	"units":       `max by (sale, status) (dd_units)`,
	"orders":      `max by (sale, status) (dd_orders)`,
	"violations":  `max by (sale, invariant) (dd_invariant_violations)`,
	"job_lag":     `max by (job) (label_replace(max by (exported_job) (dd_job_lag_seconds), "job", "$1", "exported_job", "(.+)"))`,
	"db_retries":  `sum(increase(dd_db_tx_retries_total[5s]))`,
	"faults":      `sum by (fault) (payfake_faults_total)`,
	"shops_up":    `sum(up{job="shop"})`,
	"shop_memory": `max(process_resident_memory_bytes{job="shop"})`,
}

type matrix struct {
	Data struct {
		Result []struct {
			Metric map[string]string    `json:"metric"`
			Values [][2]json.RawMessage `json:"values"`
			Value  [2]json.RawMessage   `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func (r *Runner) exportSeries(ctx context.Context, dir string, from, to time.Time) error {
	for name, query := range series {
		var m matrix
		q := url.Values{"query": {query}, "start": {stamp(from)}, "end": {stamp(to)}, "step": {"1"}}
		if err := r.get(ctx, prometheusURL+"/api/v1/query_range?"+q.Encode(), &m); err != nil {
			return fmt.Errorf("export %s: %w", name, err)
		}
		rows := [][]string{{"time", "series", "value"}}
		for _, s := range m.Data.Result {
			label, err := json.Marshal(s.Metric)
			if err != nil {
				return err
			}
			for _, v := range s.Values {
				rows = append(rows, []string{string(v[0]), string(label), strings.Trim(string(v[1]), `"`)})
			}
		}
		if err := writeCSV(filepath.Join(dir, "prom_"+name+".csv"), rows); err != nil {
			return err
		}
	}
	return nil
}

// databaseRetries counts the transactions that were run again during the sale.
func (r *Runner) databaseRetries(ctx context.Context, from, to time.Time) (int, error) {
	var m matrix
	q := url.Values{"time": {stamp(to)}, "query": {fmt.Sprintf(`sum(increase(dd_db_tx_retries_total[%ds]))`, int(to.Sub(from).Seconds())+1)}}
	if err := r.get(ctx, prometheusURL+"/api/v1/query?"+q.Encode(), &m); err != nil {
		return 0, err
	}
	if len(m.Data.Result) == 0 {
		return 0, errors.New("prometheus has no count of transaction retries")
	}
	n, err := strconv.ParseFloat(strings.Trim(string(m.Data.Result[0].Value[1]), `"`), 64)
	return int(n + 0.5), err
}

func stamp(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func writeUsage(file string, all []usage) error {
	rows := [][]string{{"second", "container", "cores", "memory"}}
	for _, u := range all {
		rows = append(rows, []string{fmt.Sprintf("%.1f", u.at), u.name, fmt.Sprintf("%.3f", u.cores), u.memory})
	}
	return writeCSV(file, rows)
}

func writeEvents(file string, log []happened) error {
	rows := [][]string{{"second", "event"}}
	for _, h := range log {
		rows = append(rows, []string{fmt.Sprintf("%.1f", h.at), h.what})
	}
	return writeCSV(file, rows)
}

func writeCSV(file string, rows [][]string) error {
	var buf bytes.Buffer
	if err := csv.NewWriter(&buf).WriteAll(rows); err != nil {
		return err
	}
	return os.WriteFile(file, buf.Bytes(), 0o600)
}
