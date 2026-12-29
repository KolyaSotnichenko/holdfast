package main

import (
	"fmt"
	"html"
	"math"
	"strings"
)

// Кольори й розміри графіків. Перші два кольори перевірено на розрізнення при
// порушеннях сприйняття кольору.
const (
	ink       = "#191919"
	muted     = "#666666"
	grid      = "#e6e6e6"
	surface   = "#ffffff"
	blue      = "#257de0"
	orange    = "#f47230"
	width     = 760
	plotLeft  = 64.0
	plotRight = 724.0
	plotTop   = 116.0
	plotH     = 250.0
)

// chart це один графік з однією віссю Y.
type chart struct {
	title, subtitle string
	xLabel, yLabel  string
	xTicks, yTicks  []tick
	xMin, xMax      float64
	yMax            float64
	logX            bool
	body            strings.Builder
}

type tick struct {
	at    float64
	label string
}

func (c *chart) x(v float64) float64 {
	lo, hi := c.xMin, c.xMax
	if c.logX {
		v, lo, hi = math.Log10(v), math.Log10(lo), math.Log10(hi)
	}
	return plotLeft + (v-lo)/(hi-lo)*(plotRight-plotLeft)
}

func (c *chart) y(v float64) float64 { return plotTop + plotH - v/c.yMax*plotH }

func (c *chart) text(x, y float64, anchor, color string, size int, s string) {
	fmt.Fprintf(&c.body, `<text x="%.1f" y="%.1f" text-anchor="%s" fill="%s" font-size="%d">%s</text>`+"\n",
		x, y, anchor, color, size, html.EscapeString(s))
}

// line малює лінію за точками (x, y). Якщо steps, значення тримається до наступної
// точки.
func (c *chart) line(color string, points [][2]float64, steps bool) {
	var d strings.Builder
	for i, p := range points {
		if i == 0 {
			fmt.Fprintf(&d, "M%.1f %.1f", c.x(p[0]), c.y(p[1]))
			continue
		}
		if steps {
			fmt.Fprintf(&d, "H%.1f", c.x(p[0]))
		}
		fmt.Fprintf(&d, "L%.1f %.1f", c.x(p[0]), c.y(p[1]))
	}
	fmt.Fprintf(&c.body, `<path d="%s" fill="none" stroke="%s" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>`+"\n", &d, color)
}

func (c *chart) dot(color string, x, y float64) {
	fmt.Fprintf(&c.body, `<circle cx="%.1f" cy="%.1f" r="4.5" fill="%s" stroke="%s" stroke-width="2"/>`+"\n", c.x(x), c.y(y), color, surface)
}

// band малює область між нижньою та верхньою лініями.
func (c *chart) band(color string, low, high [][2]float64) {
	var d strings.Builder
	for i, p := range high {
		if i == 0 {
			fmt.Fprintf(&d, "M%.1f %.1f", c.x(p[0]), c.y(p[1]))
		} else {
			fmt.Fprintf(&d, "H%.1fV%.1f", c.x(p[0]), c.y(p[1]))
		}
	}
	for i := len(low) - 1; i >= 0; i-- {
		fmt.Fprintf(&d, "V%.1fH%.1f", c.y(low[i][1]), c.x(low[max(i, 0)][0]))
	}
	fmt.Fprintf(&c.body, `<path d="%sZ" fill="%s" fill-opacity="0.12"/>`+"\n", &d, color)
}

// column малює стовпчик зі скругленим верхом і підписом. x і w у пікселях.
func (c *chart) column(color string, x, w, v float64, label string) {
	top, base := c.y(v), c.y(0)
	if h := base - top; h > 0 {
		r := min(4, h, w/2)
		fmt.Fprintf(&c.body, `<path d="M%.1f %.1fV%.1fq0 %.1f %.1f %.1fh%.1fq%.1f 0 %.1f %.1fV%.1fZ" fill="%s"/>`+"\n",
			x, base, top+r, -r, r, -r, w-2*r, r, r, r, base, color)
	}
	c.text(x+w/2, top-7, "middle", ink, 12, label)
}

// reference малює порогове значення X.
func (c *chart) reference(x float64, label string) {
	fmt.Fprintf(&c.body, `<path d="M%.1f %.1fV%.1f" stroke="%s" stroke-width="1.5" stroke-dasharray="6 4"/>`+"\n", c.x(x), plotTop, plotTop+plotH, muted)
	c.text(c.x(x)-8, plotTop+12, "end", muted, 12, label)
}

type entry struct{ color, name string }

// legend стоїть під підзаголовком.
func (c *chart) legend(entries ...entry) {
	x := plotLeft
	for _, e := range entries {
		fmt.Fprintf(&c.body, `<rect x="%.1f" y="70" width="12" height="12" rx="3" fill="%s"/>`+"\n", x, e.color)
		c.text(x+18, 80, "start", ink, 13, e.name)
		x += 18 + 7.4*float64(len([]rune(e.name))) + 24
	}
}

func (c *chart) render() string {
	const height = 432
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" font-family="system-ui, -apple-system, 'Segoe UI', Roboto, 'DejaVu Sans', sans-serif" role="img">`+"\n", width, height, width, height)
	fmt.Fprintf(&b, "<title>%s</title>\n", html.EscapeString(c.title))
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="%s"/>`+"\n", width, height, surface)
	fmt.Fprintf(&b, `<text x="24" y="32" fill="%s" font-size="17" font-weight="600">%s</text>`+"\n", ink, html.EscapeString(c.title))
	fmt.Fprintf(&b, `<text x="24" y="53" fill="%s" font-size="13">%s</text>`+"\n", muted, html.EscapeString(c.subtitle))
	for _, t := range c.yTicks {
		fmt.Fprintf(&b, `<path d="M%.1f %.1fH%.1f" stroke="%s"/>`+"\n", plotLeft, c.y(t.at), plotRight, grid)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" fill="%s" font-size="12">%s</text>`+"\n", plotLeft-8, c.y(t.at)+4, muted, t.label)
	}
	for _, t := range c.xTicks {
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="12">%s</text>`+"\n", c.x(t.at), plotTop+plotH+20, muted, html.EscapeString(t.label))
	}
	fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="%s" font-size="12">%s</text>`+"\n", plotLeft, plotTop-9, muted, html.EscapeString(c.yLabel))
	fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="12">%s</text>`+"\n", (plotLeft+plotRight)/2, plotTop+plotH+46, muted, html.EscapeString(c.xLabel))
	b.WriteString(c.body.String())
	b.WriteString("</svg>\n")
	return b.String()
}
