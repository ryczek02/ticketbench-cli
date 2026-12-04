// Package ui draws the live simulation dashboard in the terminal.
package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Palette.
var (
	cText   = lipgloss.Color("#CDD6F4")
	cDim    = lipgloss.Color("#7F849C")
	cFaint  = lipgloss.Color("#45475A")
	cAccent = lipgloss.Color("#CBA6F7")
	cGood   = lipgloss.Color("#A6E3A1")
	cBad    = lipgloss.Color("#F38BA8")
	cWarn   = lipgloss.Color("#F9E2AF")
	cGold   = lipgloss.Color("#F9D65C")
	cBg     = lipgloss.Color("#1E1E2E")
)

var engineColors = map[string]lipgloss.Color{
	"postgres": "#5DA9E9",
	"mariadb":  "#F2A541",
	"mongo":    "#5FD068",
	"valkey":   "#F25C9A",
}

var fallbackColors = []lipgloss.Color{"#89DCEB", "#FAB387", "#B4BEFE", "#F5C2E7"}

func engineColor(name string, idx int) lipgloss.Color {
	if c, ok := engineColors[name]; ok {
		return c
	}
	return fallbackColors[idx%len(fallbackColors)]
}

func fg(c lipgloss.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

var (
	sDim   = fg(cDim)
	sFaint = fg(cFaint)
	sText  = fg(cText)
	sBold  = lipgloss.NewStyle().Bold(true).Foreground(cText)
	sGood  = fg(cGood)
	sBad   = fg(cBad)
	sWarn  = fg(cWarn)
	sGold  = lipgloss.NewStyle().Bold(true).Foreground(cGold)
)

// width of a string with ANSI sequences.
func width(s string) int { return lipgloss.Width(s) }

// fit pads or truncates s to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(0, w-width(s)))
}

// spread puts left and right at both ends of a w-cell line.
func spread(left, right string, w int) string {
	gap := w - width(left) - width(right)
	if gap < 1 {
		return fit(left, w)
	}
	return left + strings.Repeat(" ", gap) + right
}

// center centers s in w cells.
func center(s string, w int) string {
	pad := (w - width(s)) / 2
	if pad <= 0 {
		return fit(s, w)
	}
	return fit(strings.Repeat(" ", pad)+s, w)
}

// box draws a rounded frame of w×h cells with a title in the top border and
// an optional badge on the right of it.
func box(title, badge string, body []string, w, h int, border lipgloss.Color) string {
	b := fg(border)
	inner := w - 4
	top := b.Render("╭─") + " " + title + " "
	right := ""
	if badge != "" {
		right = " " + badge + " " + b.Render("─╮")
	} else {
		right = b.Render("─╮")
	}
	fill := w - width(top) - width(right)
	if fill < 0 {
		top = fit(top, max(0, w-width(right)))
		fill = w - width(top) - width(right)
	}
	lines := make([]string, 0, h)
	lines = append(lines, top+b.Render(strings.Repeat("─", max(0, fill)))+right)
	for i := 0; i < h-2; i++ {
		l := ""
		if i < len(body) {
			l = body[i]
		}
		lines = append(lines, b.Render("│")+" "+fit(l, inner)+" "+b.Render("│"))
	}
	lines = append(lines, b.Render("╰"+strings.Repeat("─", max(0, w-2))+"╯"))
	return strings.Join(lines, "\n")
}

// Series is one line of a braille chart.
type Series struct {
	Values []float64
	Color  lipgloss.Color
}

var brailleBits = [2][4]rune{{0x01, 0x02, 0x04, 0x40}, {0x08, 0x10, 0x20, 0x80}}

// braille draws series in a w×h cell canvas, two points per cell column and
// four per row. The newest values sit at the right edge. With fill the area
// under the line is filled. The color of a cell is that of the last series
// drawing in it.
func braille(w, h int, maxY float64, ss []Series, fill bool) []string {
	if w <= 0 || h <= 0 {
		return nil
	}
	dw, dh := w*2, h*4
	bits := make([][]rune, h)
	cols := make([][]int, h)
	for r := range bits {
		bits[r] = make([]rune, w)
		cols[r] = make([]int, w)
		for c := range cols[r] {
			cols[r][c] = -1
		}
	}
	set := func(x, y, si int) {
		if x < 0 || x >= dw || y < 0 || y >= dh {
			return
		}
		row := h - 1 - y/4
		sub := 3 - y%4
		bits[row][x/2] |= brailleBits[x%2][sub]
		cols[row][x/2] = si
	}
	if maxY <= 0 {
		maxY = 1
	}
	for si, s := range ss {
		vals := s.Values
		if len(vals) > dw {
			vals = vals[len(vals)-dw:]
		}
		off := dw - len(vals)
		prev := -1
		for i, v := range vals {
			x := off + i
			y := int(math.Round(v / maxY * float64(dh-1)))
			y = max(0, min(dh-1, y))
			switch {
			case fill:
				if v <= 0 {
					prev = -1
					continue
				}
				for yy := 0; yy <= y; yy++ {
					set(x, yy, si)
				}
			case prev < 0:
				set(x, y, si)
			default:
				lo, hi := min(prev, y), max(prev, y)
				for yy := lo; yy <= hi; yy++ {
					set(x, yy, si)
				}
			}
			prev = y
		}
	}
	out := make([]string, h)
	for r := range bits {
		var b strings.Builder
		run, runCol := []rune{}, -2
		flush := func() {
			if len(run) == 0 {
				return
			}
			if runCol < 0 {
				b.WriteString(string(run))
			} else {
				b.WriteString(fg(ss[runCol].Color).Render(string(run)))
			}
			run = run[:0]
		}
		for c := range bits[r] {
			ch, col := ' ', cols[r][c]
			if bits[r][c] != 0 {
				ch = 0x2800 + bits[r][c]
			} else {
				col = -1
			}
			if col != runCol {
				flush()
				runCol = col
			}
			run = append(run, ch)
		}
		flush()
		out[r] = b.String()
	}
	return out
}

var sparkRunes = []rune("▁▂▃▄▅▆▇█")

// spark is a one-line sparkline of the last w values, scaled to their max.
func spark(vals []float64, w int, c lipgloss.Color) string {
	if len(vals) > w {
		vals = vals[len(vals)-w:]
	}
	mx := 0.0
	for _, v := range vals {
		mx = math.Max(mx, v)
	}
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", w-len(vals)))
	for _, v := range vals {
		if mx <= 0 || v <= 0 {
			b.WriteRune(' ')
			continue
		}
		i := int(v / mx * float64(len(sparkRunes)-1))
		b.WriteRune(sparkRunes[max(0, min(len(sparkRunes)-1, i))])
	}
	return fg(c).Render(b.String())
}

var eighths = []rune(" ▏▎▍▌▋▊▉")

// bar is a horizontal bar of frac (0..1) of w cells with eighth-cell steps.
func bar(frac float64, w int, c lipgloss.Color) string {
	if w <= 0 {
		return ""
	}
	frac = math.Max(0, math.Min(1, frac))
	units := int(math.Round(frac * float64(w*8)))
	if frac > 0 && units == 0 {
		units = 1
	}
	full, part := units/8, units%8
	s := strings.Repeat("█", full)
	if part > 0 {
		s += string(eighths[part])
	}
	return fg(c).Render(s) + strings.Repeat(" ", max(0, w-width(s)))
}

// gradient colors each rune of s along a gradient from a to b.
func gradient(s string, a, b lipgloss.Color) string {
	ra, ga, ba := hexRGB(string(a))
	rb, gb, bb := hexRGB(string(b))
	runes := []rune(s)
	var out strings.Builder
	for i, r := range runes {
		t := 0.0
		if len(runes) > 1 {
			t = float64(i) / float64(len(runes)-1)
		}
		c := fmt.Sprintf("#%02X%02X%02X", lerp(ra, rb, t), lerp(ga, gb, t), lerp(ba, bb, t))
		out.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(c)).Render(string(r)))
	}
	return out.String()
}

func lerp(a, b int, t float64) int { return int(math.Round(float64(a) + (float64(b)-float64(a))*t)) }

func hexRGB(h string) (int, int, int) {
	var r, g, b int
	_, _ = fmt.Sscanf(strings.TrimPrefix(h, "#"), "%02x%02x%02x", &r, &g, &b)
	return r, g, b
}

// shade mixes color c with black (f<1) or white (f>1).
func shade(c lipgloss.Color, f float64) lipgloss.Color {
	r, g, b := hexRGB(string(c))
	adj := func(v int) int {
		if f <= 1 {
			return int(float64(v) * f)
		}
		return v + int(float64(255-v)*(f-1))
	}
	return lipgloss.Color(fmt.Sprintf("#%02X%02X%02X", min(255, adj(r)), min(255, adj(g)), min(255, adj(b))))
}

// chip is a small colored label.
func chip(text string, bgc, fgc lipgloss.Color) string {
	return lipgloss.NewStyle().Background(bgc).Foreground(fgc).Bold(true).Padding(0, 1).Render(text)
}

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func spin(frame int) string { return string(spinner[frame%len(spinner)]) }

// scanner is an indeterminate progress bar: a bright block sweeping over a
// dim track.
func scanner(frame, w int, c lipgloss.Color) string {
	if w <= 0 {
		return ""
	}
	period := 2 * w
	p := frame % period
	if p >= w {
		p = period - p - 1
	}
	var b strings.Builder
	for i := range w {
		d := i - p
		if d < 0 {
			d = -d
		}
		switch {
		case d == 0:
			b.WriteString(fg(c).Render("█"))
		case d <= 2:
			b.WriteString(fg(shade(c, 0.7)).Render("▓"))
		case d <= 4:
			b.WriteString(fg(shade(c, 0.45)).Render("▒"))
		default:
			b.WriteString(sFaint.Render("░"))
		}
	}
	return b.String()
}
