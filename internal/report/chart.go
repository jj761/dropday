package report

import (
	"image/color"

	"dropday/internal/audit"

	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
)

var (
	blue  = color.RGBA{R: 0x1f, G: 0x77, B: 0xb4, A: 0xff}
	green = color.RGBA{R: 0x2c, G: 0xa0, B: 0x2c, A: 0xff}
	red   = color.RGBA{R: 0xd6, G: 0x27, B: 0x28, A: 0xff}
)

// palette is the fixed order of colors for lines that are told apart by name.
var palette = []color.Color{
	color.RGBA{R: 0x25, G: 0x7d, B: 0xe0, A: 0xff}, color.RGBA{R: 0xf4, G: 0x72, B: 0x30, A: 0xff}, color.RGBA{R: 0x00, G: 0xb8, B: 0x94, A: 0xff},
}

// drawUnits shows what happened to the units, second by second.
func drawUnits(file string, r Result, timeline []audit.Report) error {
	p := plot.New()
	p.Title.Text = r.Experiment + ": units over time"
	p.X.Label.Text = "seconds since the sale opened"
	p.Y.Label.Text = "units"
	p.Y.Min = 0
	p.Legend.Top = true
	p.Add(plotter.NewGrid())
	for _, series := range []struct {
		name  string
		color color.Color
		value func(audit.Report) int
	}{
		{"available", green, func(a audit.Report) int { return a.Units["available"] }},
		{"reserved", blue, func(a audit.Report) int { return a.Units["reserved"] }},
		{"held by several buyers", red, func(a audit.Report) int { return a.Oversold }},
	} {
		points := make(plotter.XYs, len(timeline))
		for i, a := range timeline {
			points[i] = plotter.XY{X: a.At.Sub(a.StartsAt).Seconds(), Y: float64(series.value(a))}
		}
		line, err := plotter.NewLine(points)
		if err != nil {
			return err
		}
		line.Color, line.Width = series.color, vg.Points(2)
		p.Add(line)
		p.Legend.Add(series.name, line)
	}
	return p.Save(9*vg.Inch, 4.5*vg.Inch, file)
}
