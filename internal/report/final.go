package report

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
	"gonum.org/v1/plot/vg/draw"
	"gonum.org/v1/plot/vg/vgimg"
)

// promoted are the files of a run that are worth keeping. The raw history is far too large.
var promoted = []string{"result.json", "claims.json", "bugs.json", "lin.json", "report.md", "units.png", "claims.png", "lin.html", "events.csv"}

// Final copies the newest valid run of each experiment from runsDir to outDir, draws the headline chart
// and writes the tables into outDir and the readme. It returns one line for each experiment that says what was done.
func Final(runsDir, outDir, readme string) ([]string, error) {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, err
	}
	chosen, rejected := map[string]string{}, map[string]string{}
	for _, e := range entries { // sorted by name, which starts with the time
		_, name, ok := strings.Cut(e.Name(), "-")
		if !ok || !e.IsDir() || !strings.HasPrefix(name, "X") || strings.HasPrefix(name, "X6-") { // X6 has a run for each bug
			continue
		}
		dir := filepath.Join(runsDir, e.Name())
		problems, err := problemsOf(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue // it was interrupted
		}
		if err != nil {
			return nil, err
		}
		if len(problems) > 0 {
			rejected[name] = problems[0]
			continue
		}
		chosen[name] = dir
	}
	var said []string
	for name, dir := range chosen {
		if err := promote(dir, filepath.Join(outDir, name)); err != nil {
			return nil, err
		}
		said = append(said, name+": promoted "+filepath.Base(dir))
	}
	for name, why := range rejected {
		if chosen[name] == "" {
			said = append(said, name+": no valid run; the newest one says: "+why)
		}
	}
	slices.Sort(said)
	missing, err := headline(filepath.Join(outDir, "headline.png"), chosen)
	if len(missing) > 0 {
		said = append(said, "headline.png: not drawn, because there is no valid run of "+strings.Join(missing, ", "))
	}
	if err != nil {
		return said, err
	}
	text, err := tables(outDir)
	if err != nil {
		return said, err
	}
	return said, errors.Join(os.WriteFile(filepath.Join(outDir, "README.md"), []byte("# Results\n\n"+text), 0o600), updateReadme(readme, text))
}

// problemsOf reads why a run may not be used. Runs with uncommitted code cannot be repeated by anybody.
func problemsOf(dir string) ([]string, error) {
	var claims Claims
	err := readJSON(dir, "claims.json", &claims)
	if err == nil {
		return withDirty(claims.Problems(), claims.Dirty), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var bugs Bugs
	if err = readJSON(dir, "bugs.json", &bugs); err == nil {
		return withDirty(bugs.Failed, bugs.Dirty), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var r Result
	if err := readJSON(dir, "result.json", &r); err != nil {
		return nil, err
	}
	return withDirty(r.Problems, r.Dirty), nil
}

func withDirty(problems []string, dirty bool) []string {
	if dirty {
		return append(problems, "the code had uncommitted changes")
	}
	return problems
}

func promote(from, to string) error {
	if err := os.MkdirAll(to, 0o750); err != nil {
		return err
	}
	for _, name := range promoted {
		raw, err := os.ReadFile(filepath.Join(from, name)) // #nosec G304 -- fixed file names in our own folder
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(to, name), raw, 0o600); err != nil { // #nosec G703 -- fixed file names in our own folder
			return err
		}
	}
	source, err := json.MarshalIndent(map[string]string{"run": filepath.Base(from)}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(to, "source.json"), append(source, '\n'), 0o600)
}

// headline puts the four results that matter most into one picture.
func headline(file string, runs map[string]string) (missing []string, err error) {
	for _, name := range []string{"X1-naive", "X1-unit_rows", "X2", "X3"} {
		if runs[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return missing, nil
	}
	oversold, err := oversoldPlot(runs["X1-naive"], runs["X1-unit_rows"])
	if err != nil {
		return nil, err
	}
	var claims Claims
	if err := readJSON(runs["X2"], "claims.json", &claims); err != nil {
		return nil, err
	}
	contention, err := claims.plot()
	if err != nil {
		return nil, err
	}
	chaos, err := chaosPlot(runs["X3"])
	if err != nil {
		return nil, err
	}
	money, err := moneyPlot(runs["X3"])
	if err != nil {
		return nil, err
	}
	img := vgimg.New(16*vg.Inch, 9*vg.Inch)
	plots := [][]*plot.Plot{{oversold, contention}, {chaos, money}}
	pad := vg.Points(14)
	tiles := draw.Tiles{Rows: 2, Cols: 2, PadX: 2 * pad, PadY: 2 * pad, PadTop: pad, PadBottom: pad, PadLeft: pad, PadRight: pad}
	for i, row := range plot.Align(plots, tiles, draw.New(img)) {
		for j, canvas := range row {
			plots[i][j].Draw(canvas)
		}
	}
	f, err := os.Create(filepath.Clean(file))
	if err != nil {
		return nil, err
	}
	_, err = vgimg.PngCanvas{Canvas: img}.WriteTo(f)
	return nil, errors.Join(err, f.Close())
}

func newPlot(title, x, y string) *plot.Plot {
	p := plot.New()
	p.Title.Text, p.X.Label.Text, p.Y.Label.Text = title, x, y
	p.Title.Padding = vg.Points(8)
	p.Y.Min = 0
	p.Add(plotter.NewGrid())
	return p
}

func oversoldPlot(naive, unitRows string) (*plot.Plot, error) {
	p := newPlot("Units sold to more than one buyer", "seconds since the sale opened", "units")
	p.Legend.Top, p.Legend.Left = true, true
	for i, line := range []struct{ name, dir string }{{"naive", naive}, {"unit_rows (final design)", unitRows}} {
		timeline, err := readTimeline(line.dir)
		if err != nil {
			return nil, err
		}
		points := make(plotter.XYs, len(timeline))
		for j, a := range timeline {
			points[j] = plotter.XY{X: a.At.Sub(a.StartsAt).Seconds(), Y: float64(a.Oversold)}
		}
		l, err := plotter.NewLine(points)
		if err != nil {
			return nil, err
		}
		l.Color, l.Width = palette[1-i], vg.Points(2.5) // the final design is blue everywhere
		p.Add(l)
		p.Legend.Add(line.name, l)
	}
	return p, nil
}

func chaosPlot(dir string) (*plot.Plot, error) {
	p := newPlot("X3: broken invariants while the shop is being broken", "seconds since the sale opened", "violations found by the audit")
	timeline, err := readTimeline(dir)
	if err != nil {
		return nil, err
	}
	points := make(plotter.XYs, len(timeline))
	for i, a := range timeline {
		points[i].X = a.At.Sub(a.StartsAt).Seconds()
		for _, v := range a.Violations {
			points[i].Y += float64(v.Count)
		}
	}
	line, err := plotter.NewLine(points)
	if err != nil {
		return nil, err
	}
	line.Color, line.Width = palette[0], vg.Points(3)
	events, err := readEvents(dir)
	if err != nil {
		return nil, err
	}
	marks, err := plotter.NewScatter(events)
	if err != nil {
		return nil, err
	}
	marks.Color, marks.Shape, marks.Radius = palette[1], draw.TriangleGlyph{}, vg.Points(5)
	p.Add(line, marks)
	p.Legend.Top = true
	p.Legend.Add("violations", line)
	p.Legend.Add("a server killed, a database restarted, the network slowed, ...", marks)
	p.Y.Max = max(p.Y.Max, 5)
	return p, nil
}

func readEvents(dir string) (plotter.XYs, error) {
	f, err := os.Open(filepath.Join(filepath.Clean(dir), "events.csv"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, err
	}
	var out plotter.XYs
	for _, row := range rows[min(1, len(rows)):] {
		at, err := strconv.ParseFloat(row[0], 64)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(row[1], "again") && !strings.Contains(row[1], "outage:false") {
			out = append(out, plotter.XY{X: at, Y: 1})
		}
	}
	return out, nil
}

func moneyPlot(dir string) (*plot.Plot, error) {
	r, err := Load(dir)
	if err != nil {
		return nil, err
	}
	p := newPlot("X3: what happened to the money", "", "orders")
	names := []string{"paid", "late payment refunded", "lost webhook recovered", "lost answer recovered", "charged twice"}
	values := plotter.Values{float64(r.Paid), float64(r.Recovery.Refunds), float64(r.Recovery.DroppedWebhooks), float64(r.Recovery.AmbiguousCreates), float64(r.DoubleCharged)}
	bars, err := plotter.NewBarChart(values, vg.Points(36))
	if err != nil {
		return nil, err
	}
	bars.Color, bars.LineStyle.Width = palette[0], 0
	points, labels := make(plotter.XYs, len(values)), make([]string, len(values))
	for i, v := range values {
		points[i], labels[i] = plotter.XY{X: float64(i), Y: v}, fmt.Sprintf("%.0f", v)
	}
	numbers, err := plotter.NewLabels(plotter.XYLabels{XYs: points, Labels: labels})
	if err != nil {
		return nil, err
	}
	numbers.Offset = vg.Point{X: vg.Points(-6), Y: vg.Points(4)}
	p.Add(bars, numbers)
	p.NominalX(names...)
	p.Y.Max *= 1.1
	return p, nil
}
