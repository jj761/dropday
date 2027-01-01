package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"dropday/internal/swarm"

	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
	"gonum.org/v1/plot/vg/draw"
)

// Claims is the result of the contention experiment.
type Claims struct {
	Commit     string             `json:"commit"`
	Dirty      bool               `json:"dirty"`
	Units      int                `json:"units"`
	BusiestCPU map[string]float64 `json:"busiest_cpu"`
	Lines      []ClaimLine        `json:"lines"`
}

// ClaimLine is one variant with growing numbers of workers.
type ClaimLine struct {
	Name    string              `json:"name"`
	Results []swarm.ClaimResult `json:"results"`
}

// Problems says why the numbers may not be used.
func (c Claims) Problems() []string {
	var out []string
	for _, tool := range tools {
		if used := c.BusiestCPU[tool]; used > maxToolCPU {
			out = append(out, fmt.Sprintf("invalid run: %s used %.0f %% of its CPU limit, so it may have been the bottleneck", tool, 100*used))
		}
	}
	return out
}

// Write stores claims.json, report.md and claims.png.
func (c Claims) Write(dir string) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	p, err := c.plot()
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# X2: reservations per second with more and more workers\n\nEach worker reserves a unit and gives it back at once. The sale has %d units, so they never run out.\n\n", c.Units)
	for _, p := range c.Problems() {
		fmt.Fprintf(&b, "- PROBLEM: %s\n", p)
	}
	b.WriteString("\n| Variant | Workers | Reserves/s | p50 / p99 | Refused |\n|---|---|---|---|---|\n")
	for _, l := range c.Lines {
		for _, r := range l.Results {
			fmt.Fprintf(&b, "| %s | %d | %.0f | %.0f / %.0f ms | %d |\n", l.Name, r.Workers, r.PerSecond, r.Latency.P50, r.Latency.P99, r.Refused)
		}
	}
	fmt.Fprintf(&b, "\nPostgres used up to %.0f %% of its CPU limit.\n\n![reserves per second](claims.png)\n\nCommit %s%s.\n",
		100*c.BusiestCPU["postgres"], c.Commit, map[bool]string{true: " with uncommitted changes"}[c.Dirty])
	return errors.Join(
		os.WriteFile(filepath.Join(dir, "claims.json"), append(raw, '\n'), 0o600),
		os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o600),
		p.Save(9*vg.Inch, 4.5*vg.Inch, filepath.Join(dir, "claims.png")),
	)
}

func (c Claims) plot() (*plot.Plot, error) {
	p := newPlot("X2: how each design copes with contention", "workers at once", "successful reserves per second")
	p.X.Scale = plot.LogScale{}
	p.Legend.Top, p.Legend.Left = true, true
	var ticks plot.ConstantTicks
	for i, l := range c.Lines {
		points := make(plotter.XYs, len(l.Results))
		for j, r := range l.Results {
			points[j] = plotter.XY{X: float64(r.Workers), Y: r.PerSecond}
			if i == 0 {
				ticks = append(ticks, plot.Tick{Value: float64(r.Workers), Label: strconv.Itoa(r.Workers)})
			}
		}
		line, dots, err := plotter.NewLinePoints(points)
		if err != nil {
			return nil, err
		}
		line.Color, line.Width = claimColors[i%len(claimColors)], vg.Points(2)
		dots.Color, dots.Shape, dots.Radius = line.Color, draw.CircleGlyph{}, vg.Points(4)
		p.Add(line, dots)
		p.Legend.Add(l.Name, line, dots)
	}
	p.X.Tick.Marker = ticks
	roomForLegend(p)
	return p, nil
}

// The final design comes second in the experiment, and is blue as in every other chart.
var claimColors = []color.Color{palette[1], palette[0], palette[2]}
