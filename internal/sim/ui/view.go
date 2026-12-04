package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/ryczek02/ticketbench-cli/internal/sim"
)

// frameState is what the model adds to a snapshot for drawing.
type frameState struct {
	w, h     int
	frame    int
	quitting bool
}

// standings ranks the live engines and finds the best value of each metric.
type standings struct {
	rank     map[int]int // engine idx -> rank by current throughput
	order    []int       // positions in Snapshot.Engines, best first
	leader   int         // engine idx, -1 when nobody has throughput yet
	bestP99  int
	worstP99 int
	bestRush int // fastest last rush
	maxRate  float64
	opMax    map[string]float64
	opMin    map[string]float64
}

func rank(s sim.Snapshot) standings {
	st := standings{rank: map[int]int{}, leader: -1, bestP99: -1, worstP99: -1, bestRush: -1,
		opMax: map[string]float64{}, opMin: map[string]float64{}}
	var live []int
	for i, e := range s.Engines {
		if e.Failed == "" {
			live = append(live, i)
		}
		for _, p := range e.Series {
			st.maxRate = math.Max(st.maxRate, p.Rate)
		}
	}
	slices.SortStableFunc(live, func(a, b int) int {
		ra, rb := s.Engines[a].Rate, s.Engines[b].Rate
		switch {
		case ra > rb:
			return -1
		case ra < rb:
			return 1
		}
		return 0
	})
	st.order = live
	var bestP99, worstP99 float64
	var bestRush time.Duration
	for r, i := range live {
		e := s.Engines[i]
		st.rank[e.Idx] = r + 1
		if r == 0 && e.Rate > 0 {
			st.leader = e.Idx
		}
		if e.P99 > 0 && (st.bestP99 < 0 || e.P99 < bestP99) {
			st.bestP99, bestP99 = e.Idx, e.P99
		}
		if e.P99 > 0 && (st.worstP99 < 0 || e.P99 > worstP99) {
			st.worstP99, worstP99 = e.Idx, e.P99
		}
		if n := len(e.Rushes); n > 0 && n == s.RushSeq && !e.RushOn {
			if st.bestRush < 0 || e.Rushes[n-1].Took < bestRush {
				st.bestRush, bestRush = e.Idx, e.Rushes[n-1].Took
			}
		}
		for _, o := range e.Ops2 {
			if o.Count == 0 {
				continue
			}
			st.opMax[o.ID] = math.Max(st.opMax[o.ID], o.MeanMs)
			if m, ok := st.opMin[o.ID]; !ok || o.MeanMs < m {
				st.opMin[o.ID] = o.MeanMs
			}
		}
	}
	if st.worstP99 == st.bestP99 {
		st.worstP99 = -1
	}
	return st
}

func clock(d time.Duration) string {
	d = d.Round(time.Second)
	if d >= time.Hour {
		return fmt.Sprintf("%d:%02d:%02d", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
	}
	return fmt.Sprintf("%02d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// render draws the whole screen, exactly f.h lines of f.w cells.
func render(s sim.Snapshot, f frameState) string {
	if f.w < 60 || f.h < 20 {
		return center(sWarn.Render(fmt.Sprintf("terminal too small (%dx%d), need at least 60x20", f.w, f.h)), f.w)
	}
	var body string
	if s.Phase == sim.PhaseSeed {
		body = seedScreen(s, f, f.h-3)
	} else {
		body = liveScreen(s, f, f.h-3)
	}
	return strings.Join([]string{header(s, f), subheader(s, f), body, footer(s, f)}, "\n")
}

func header(s sim.Snapshot, f frameState) string {
	left := gradient(" ⚡ TICKETBENCH ", "#CBA6F7", "#89DCEB") + sDim.Render("live database arena  ")
	switch s.Phase {
	case sim.PhaseSeed:
		left += chip(spin(f.frame)+" SEEDING", "#F9E2AF", cBg)
	case sim.PhaseRun:
		dot := lipgloss.Color("#F38BA8")
		if (f.frame/4)%2 == 1 {
			dot = "#8C3A52"
		}
		left += lipgloss.NewStyle().Background(lipgloss.Color("#313244")).Foreground(dot).Bold(true).Padding(0, 0, 0, 1).Render("●") +
			chip("LIVE "+clock(s.Elapsed), "#313244", cText)
	default:
		left += chip("■ FINISHED "+clock(s.Elapsed), "#A6E3A1", cBg)
	}
	if s.Paused {
		left += " " + chip("❚❚ PAUSED", "#F9E2AF", cBg)
	}
	if s.Cfg.Fake {
		left += " " + chip("FAKE DATA · no database", "#F38BA8", cBg)
	}
	idx := "idx on"
	if !s.Cfg.Indexes {
		idx = "idx off"
	}
	parts := []string{
		sBold.Render(fmt.Sprint(s.Users)) + sDim.Render(" users/engine"),
		sBold.Render(sim.Short(float64(s.Cfg.Tickets))) + sDim.Render(" tickets"),
		sDim.Render("mix ") + fg(cAccent).Bold(true).Render(s.Mix.Name),
		sDim.Render(idx),
	}
	if s.Phase == sim.PhaseSeed {
		parts[0] = sBold.Render(fmt.Sprint(s.Cfg.Users)) + sDim.Render(" users/engine")
	}
	return spread(left, strings.Join(parts, sFaint.Render(" │ "))+" ", f.w)
}

func subheader(s sim.Snapshot, f frameState) string {
	if s.Phase == sim.PhaseSeed {
		return fit(sDim.Render(fmt.Sprintf(" every store generates the same %s-ticket dataset from seed %d and bulk-loads it; then secondary indexes", sim.Short(float64(s.Cfg.Tickets)), s.Cfg.Seed)), f.w)
	}
	left := sDim.Render(" " + s.Mix.Desc)
	right := ""
	switch {
	case s.Phase == sim.PhaseDone:
	case anyRush(s):
		right = fg(cGold).Bold(true).Render(fmt.Sprintf("%s TICKET RUSH #%d in progress ", spin(f.frame), s.RushSeq))
	case s.RushIn > 0:
		right = sDim.Render(fmt.Sprintf("next ticket rush in %ds ", int(s.RushIn.Seconds()+0.99)))
	}
	return spread(left, right, f.w)
}

func anyRush(s sim.Snapshot) bool {
	for _, e := range s.Engines {
		if e.RushOn {
			return true
		}
	}
	return false
}

func key(k, label string) string {
	return lipgloss.NewStyle().Foreground(cBg).Background(cAccent).Bold(true).Padding(0, 1).Render(k) + sDim.Render(" "+label+"  ")
}

func footer(s sim.Snapshot, f frameState) string {
	var left string
	switch {
	case f.quitting:
		left = sWarn.Render(" " + spin(f.frame) + " stopping virtual users…")
	case s.Phase == sim.PhaseDone:
		left = " " + key("q", "exit and print the summary")
	case s.Phase == sim.PhaseSeed:
		left = " " + key("q", "quit")
	default:
		left = " " + key("q", "quit") + key("space", "pause") + key("r", "rush now") + key("m", "mix") + key("+/-", "users")
	}
	right := sFaint.Render("latency = time inside the database · same users, same operations on every engine ")
	return spread(left, right, f.w)
}

// ---------------------------------------------------------------- seeding

func seedScreen(s sim.Snapshot, f frameState, h int) string {
	n := len(s.Engines)
	boxH := min(h-5, 4+n*3)
	logH := h - boxH
	iw := f.w - 4
	var maxLoad time.Duration
	for _, e := range s.Engines {
		maxLoad = max(maxLoad, e.Seed.Load)
	}
	labelW := 24
	tailW := 40
	barW := max(8, min(80, iw-labelW-tailW-2))
	var lines []string
	lines = append(lines, "")
	for _, e := range s.Engines {
		c := engineColor(e.Name, e.Idx)
		st := e.Seed
		label := fit(fg(c).Bold(true).Render("● "+e.Label)+" "+sDim.Render(e.Version), labelW)
		var track, tail string
		elapsed := time.Since(st.StageStart)
		switch st.Stage {
		case sim.StageWait:
			track = sFaint.Render(strings.Repeat("░", barW))
			tail = sDim.Render("waiting")
		case sim.StageReset:
			track = sFaint.Render(strings.Repeat("░", barW))
			tail = sWarn.Render(spin(f.frame) + " dropping old data")
		case sim.StageLoad:
			track = scanner(f.frame, barW, c)
			tail = fg(c).Render(spin(f.frame)+" loading ") + sBold.Render(sim.Dur(elapsed))
		case sim.StageIndexes:
			track = bar(frac(st.Load, maxLoad), barW, c)
			tail = sBold.Render(sim.Dur(st.Load)) + fg(c).Render(" "+spin(f.frame)+" building indexes")
		case sim.StageReady:
			track = bar(frac(st.Load, maxLoad), barW, c)
			medal := sDim.Render(fmt.Sprintf("#%d", st.Rank))
			if st.Rank == 1 {
				medal = sGold.Render("♛ #1")
			}
			tail = sBold.Render(sim.Dur(st.Load)) + sDim.Render(" load · ") + sGood.Render("✓ ready ") + sDim.Render(sim.Dur(st.Total)+" ") + medal
		case sim.StageSkipped:
			track = sFaint.Render(strings.Repeat("·", barW))
			tail = sDim.Render("skipped (--no-seed)")
		case sim.StageFailed:
			track = sBad.Render(strings.Repeat("╳", barW))
			tail = sBad.Render("✗ failed")
		}
		lines = append(lines, label+" "+track+" "+fit(tail, tailW))
		detail := ""
		switch {
		case st.Err != "":
			detail = sBad.Render(st.Err)
		case st.Checksum != "":
			detail = sDim.Render(fmt.Sprintf("reset %s · %s rows · checksum %s", sim.Dur(st.Reset), sim.HumanInt(st.Rows), st.Checksum))
			if st.Indexes > 0 {
				detail += sDim.Render(" · indexes " + sim.Dur(st.Indexes))
			}
		}
		lines = append(lines, strings.Repeat(" ", labelW+1)+detail, "")
	}
	if s.Checksum != "" {
		lines = append(lines, center(sGood.Render("✓ checksums match: all databases hold exactly the same rows · opening the doors…"), iw))
	}
	title := sBold.Render("SEEDING RACE") + sDim.Render(fmt.Sprintf(" · %s tickets · seed %d", sim.HumanInt(s.Cfg.Tickets), s.Cfg.Seed))
	top := box(title, sDim.Render(clock(s.Elapsed)), lines, f.w, boxH, cAccent)
	return top + "\n" + eventsBox(s, f.w, logH)
}

func frac(a, b time.Duration) float64 {
	if b <= 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// ---------------------------------------------------------------- live

func liveScreen(s sim.Snapshot, f frameState, h int) string {
	st := rank(s)
	n := len(s.Engines)
	cols := min(n, max(1, f.w/31))
	if cols == 3 && n == 4 {
		cols = 2
	}
	rows := (n + cols - 1) / cols
	bottomH := 0
	switch {
	case h >= 44:
		bottomH = 14
	case h >= 34:
		bottomH = 11
	case h >= 26:
		bottomH = 8
	}
	if rows > 1 && h-bottomH < rows*16 {
		bottomH = max(0, min(bottomH, h-rows*16))
		if bottomH < 7 {
			bottomH = 0
		}
	}
	panelH := (h - bottomH) / rows
	var grid []string
	for r := range rows {
		ph := panelH
		if r == rows-1 && bottomH == 0 {
			ph = h - (rows-1)*panelH // the last row takes the spare lines
		}
		var row []string
		for c := range cols {
			i := r*cols + c
			if i >= n {
				break
			}
			w := f.w / cols
			if c == cols-1 {
				w = f.w - (cols-1)*(f.w/cols)
			}
			row = append(row, enginePanel(s, s.Engines[i], st, f, w, ph, f.w/cols-4))
		}
		grid = append(grid, lipgloss.JoinHorizontal(lipgloss.Top, row...))
	}
	out := strings.Join(grid, "\n")
	rest := h - rows*panelH
	if bottomH == 0 {
		return out
	}
	if rest <= 0 {
		return out
	}
	if rest < 7 {
		return out + "\n" + strings.TrimSuffix(strings.Repeat(strings.Repeat(" ", f.w)+"\n", rest), "\n")
	}
	return out + "\n" + bottom(s, st, f, rest)
}

func section(name, right string, w int) string {
	l := sFaint.Render("─ ") + sDim.Render(name) + " "
	r := ""
	if right != "" {
		r = " " + sFaint.Render(right) + sFaint.Render(" ─")
	}
	if width(l)+width(r)+2 > w {
		r = ""
	}
	return l + sFaint.Render(strings.Repeat("─", max(0, w-width(l)-width(r)))) + r
}

// enginePanel draws one engine. base is the inner width of the narrowest
// panel in the row: the compact choices follow it, so all panels look alike
// even when the last one is a few cells wider.
func enginePanel(s sim.Snapshot, e sim.EngineSnap, st standings, f frameState, w, h, base int) string {
	c := engineColor(e.Name, e.Idx)
	iw, ih := w-4, h-2
	title := fg(c).Bold(true).Render("● "+e.Label) + " " + sDim.Render(e.Version)
	border := shade(c, 0.55)
	badge := ""
	if r := st.rank[e.Idx]; r > 0 && s.Phase != sim.PhaseSeed {
		badge = sDim.Render(fmt.Sprintf("#%d", r))
	}
	if st.leader == e.Idx {
		badge, border = sGold.Render("♛ #1"), cGold
	}
	if e.Failed != "" {
		var body []string
		body = append(body, "", sBad.Render("✗ out of the race"), "")
		for _, l := range wrap(e.Failed, iw) {
			body = append(body, sBad.Render(l))
		}
		return box(title, sBad.Render("DNF"), body, w, h, cBad)
	}

	var lines []string
	// throughput
	trend := ""
	if len(e.Series) >= 8 {
		now, before := avg(e.Series[len(e.Series)-2:]), avg(e.Series[len(e.Series)-8:len(e.Series)-6])
		if before > 0 {
			d := (now - before) / before * 100
			switch {
			case d >= 3:
				trend = sGood.Render(fmt.Sprintf("▲%.0f%%", d))
			case d <= -3:
				trend = sBad.Render(fmt.Sprintf("▼%.0f%%", -d))
			default:
				trend = sDim.Render("▶")
			}
		}
	}
	rate := fg(c).Bold(true).Render(sim.HumanInt(int64(math.Round(e.Rate)))) + sDim.Render(" ops/s ") + trend
	lines = append(lines, spread(rate, sDim.Render("avg "+sim.Short(e.AvgRate)+"/s"), iw))

	// layout of the rest
	k := len(e.Ops2)
	fixed := 1 + 1 + 1 + 1 + 3 // rate, latency, p99 trend, counters, rush
	remaining := ih - fixed
	ch := max(2, min(14, remaining-(k+1)))
	if remaining < 2 {
		ch = max(1, remaining)
	}
	opsRoom := remaining - ch

	rates := make([]float64, len(e.Series))
	p99s := make([]float64, len(e.Series))
	for i, p := range e.Series {
		rates[i], p99s[i] = p.Rate, p.P99
	}
	lines = append(lines, braille(iw, ch, st.maxRate*1.05, []Series{{rates, c}}, true)...)

	latStyle := func(v float64, best, worst bool) string {
		switch {
		case best:
			return sGood.Bold(true).Render(sim.Ms(v))
		case worst:
			return sBad.Render(sim.Ms(v))
		}
		return sText.Render(sim.Ms(v))
	}
	narrow := base < 40
	lat := sDim.Render("p50 ") + sText.Render(sim.Ms(e.P50)) + sDim.Render("  p95 ") + sText.Render(sim.Ms(e.P95)) +
		sDim.Render("  p99 ") + latStyle(e.P99, st.bestP99 == e.Idx, st.worstP99 == e.Idx)
	if narrow {
		lat = sDim.Render("p50 ") + sText.Render(sim.Ms(e.P50)) + sDim.Render(" p99 ") + latStyle(e.P99, st.bestP99 == e.Idx, st.worstP99 == e.Idx)
	}
	lines = append(lines, lat)
	lines = append(lines, sDim.Render("p99 ")+spark(p99s, iw-4, shade(c, 0.75)))
	errS := sDim.Render("0")
	if e.Errs > 0 {
		errS = sBad.Bold(true).Render(sim.Short(float64(e.Errs)))
	}
	tmo := sDim.Render("0")
	if e.TmOut > 0 {
		tmo = sWarn.Render(sim.Short(float64(e.TmOut)))
	}
	counters := sDim.Render("done ") + sText.Render(sim.Short(float64(e.Ops))) + sDim.Render("  err ") + errS +
		sDim.Render("  t/o ") + tmo
	lines = append(lines, spread(counters, sDim.Render(fmt.Sprintf("%d users", e.Users)), iw))

	// ticket rush
	lines = append(lines, section("ticket rush", fmt.Sprintf("%d done", len(e.Rushes)), iw))
	soldFmt := "#%d sold %d seats in "
	if narrow {
		soldFmt = "#%d: %d seats "
	}
	switch {
	case e.RushOn:
		lines = append(lines,
			fg(cGold).Render(spin(f.frame)+" fans grabbing seats… ")+sBold.Render(sim.Dur(e.RushFor)),
			scanner(f.frame, iw, c))
	case len(e.Rushes) > 0:
		r := e.Rushes[len(e.Rushes)-1]
		took := sBold.Render(sim.Dur(r.Took))
		if st.bestRush == e.Idx {
			took = sGood.Bold(true).Render(sim.Dur(r.Took)) + sGold.Render(" ★")
		}
		ok := sGood.Render("✓ consistent")
		if !r.Consistent {
			ok = sBad.Bold(true).Render("✗ INCONSISTENT")
		}
		if narrow {
			ok = sGood.Render("✓")
			if !r.Consistent {
				ok = sBad.Bold(true).Render("✗")
			}
		}
		detail := fmt.Sprintf("%d fans · %s tries · %s conflicts · p99 %s",
			r.Clients, sim.Short(float64(r.Attempts)), sim.Short(float64(r.Conflicts)), sim.Dur(r.P99))
		if len([]rune(detail)) > iw {
			detail = fmt.Sprintf("%d fans · %s tries · %s confl.", r.Clients, sim.Short(float64(r.Attempts)), sim.Short(float64(r.Conflicts)))
		}
		if len([]rune(detail)) > iw {
			detail = fmt.Sprintf("%s tries · %s conflicts", sim.Short(float64(r.Attempts)), sim.Short(float64(r.Conflicts)))
		}
		lines = append(lines,
			spread(sDim.Render(fmt.Sprintf(soldFmt, len(e.Rushes), r.Successes))+took, ok, iw),
			sDim.Render(detail))
	case e.RushErr != "":
		lines = append(lines, sBad.Render("✗ "+e.RushErr), "")
	default:
		lines = append(lines, sDim.Render("waiting for the first rush (r = now)"), "")
	}

	// operations
	if opsRoom >= 2 {
		title := "avg latency per operation"
		if narrow {
			title = "avg latency"
		}
		lines = append(lines, section(title, "slower →", iw))
		nameW, valW := 16, 7
		if base < 36 {
			nameW = 13
		}
		showID := base >= 44
		if showID {
			nameW = 17
		}
		barW := iw - nameW - valW - 2
		if showID {
			barW -= 3
		}
		for i, o := range e.Ops2 {
			if i >= opsRoom-1 {
				break
			}
			name := o.Name
			if showID {
				name = sFaint.Render(o.ID+" ") + sText.Render(name)
			} else {
				name = sText.Render(name)
			}
			val := sDim.Render("–")
			b := ""
			if o.Count > 0 {
				vs := sText
				if st.opMin[o.ID] == o.MeanMs && st.opMax[o.ID] > st.opMin[o.ID] {
					vs = sGood.Bold(true)
				}
				val = vs.Render(sim.Ms(o.MeanMs))
				b = bar(o.MeanMs/st.opMax[o.ID], barW, shade(c, 0.85))
			}
			if o.Errs > 0 {
				b = fit(b, barW-1) + sBad.Render("!")
			}
			lines = append(lines, fit(name, nameW+boolInt(showID)*3)+" "+lipgloss.PlaceHorizontal(valW, lipgloss.Right, val)+" "+b)
		}
	}
	return box(title, badge, lines, w, h, border)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func avg(ps []sim.Point) float64 {
	if len(ps) == 0 {
		return 0
	}
	var t float64
	for _, p := range ps {
		t += p.Rate
	}
	return t / float64(len(ps))
}

func wrap(s string, w int) []string {
	var out []string
	for len([]rune(s)) > w && w > 0 {
		r := []rune(s)
		cut := w
		for i := w; i > w/2; i-- {
			if r[i] == ' ' {
				cut = i
				break
			}
		}
		out = append(out, string(r[:cut]))
		s = strings.TrimLeft(string(r[cut:]), " ")
	}
	return append(out, s)
}

// ---------------------------------------------------------------- bottom

func bottom(s sim.Snapshot, st standings, f frameState, h int) string {
	if f.w < 110 {
		return standingsBox(s, st, f, f.w, h)
	}
	lw := f.w * 52 / 100
	return lipgloss.JoinHorizontal(lipgloss.Top, raceChart(s, st, lw, h), standingsBox(s, st, f, f.w-lw, h))
}

func raceChart(s sim.Snapshot, st standings, w, h int) string {
	iw, ih := w-4, h-2
	axisW := 6
	cw := iw - axisW - 1
	ch := max(1, ih-2)
	var ss []Series
	for _, e := range s.Engines {
		if e.Failed != "" {
			continue
		}
		v := make([]float64, len(e.Series))
		for i, p := range e.Series {
			v[i] = p.Rate
		}
		ss = append(ss, Series{v, engineColor(e.Name, e.Idx)})
	}
	// Draw the leader last so it stays on top.
	slices.SortStableFunc(ss, func(a, b Series) int {
		la, lb := last(a.Values), last(b.Values)
		switch {
		case la < lb:
			return -1
		case la > lb:
			return 1
		}
		return 0
	})
	mx := st.maxRate * 1.05
	plot := braille(cw, ch, mx, ss, false)
	var lines []string
	for i, l := range plot {
		label := ""
		switch i {
		case 0:
			label = sim.Short(mx)
		case ch / 2:
			label = sim.Short(mx / 2)
		case ch - 1:
			label = "0"
		}
		lines = append(lines, sDim.Render(lipgloss.PlaceHorizontal(axisW, lipgloss.Right, label))+sFaint.Render("┤")+l)
	}
	secs := float64(cw*2) * sim.Tick.Seconds()
	lines = append(lines, strings.Repeat(" ", axisW)+sFaint.Render("└"+strings.Repeat("─", max(0, cw-12))+fmt.Sprintf(" -%.0fs..now", secs)))
	var legend []string
	for _, e := range s.Engines {
		if e.Failed == "" {
			legend = append(legend, fg(engineColor(e.Name, e.Idx)).Render("━━ "+e.Label))
		}
	}
	lines = append(lines, strings.Repeat(" ", axisW+1)+strings.Join(legend, "  "))
	return box(sBold.Render("THROUGHPUT RACE")+sDim.Render(" · successful ops/s"), "", lines, w, h, cFaint)
}

func last(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	return v[len(v)-1]
}

func standingsBox(s sim.Snapshot, st standings, f frameState, w, h int) string {
	iw, ih := w-4, h-2
	var lines []string
	showRush := iw >= 62
	nameW := 12
	fixed := 3 + nameW + 9 + 11
	if showRush {
		fixed += 12
	}
	barW := max(3, iw-fixed-1)
	head := fmt.Sprintf("%-3s%-*s%-*s%9s%11s", "#", nameW, "engine", barW+1, "throughput", "ops/s", "p99")
	if showRush {
		head += fmt.Sprintf("%12s", "last rush")
	}
	lines = append(lines, sFaint.Render(head))
	for r, i := range st.order {
		e := s.Engines[i]
		c := engineColor(e.Name, e.Idx)
		pos := sDim.Render(fmt.Sprintf("%-3d", r+1))
		name := fg(c).Bold(true).Render(e.Label)
		if st.leader == e.Idx {
			pos = sGold.Render("♛  ")
		}
		fr := 0.0
		if top := s.Engines[st.order[0]].Rate; top > 0 {
			fr = e.Rate / top
		}
		rate := sBold.Render(sim.Short(e.Rate))
		p99 := sText.Render(sim.Ms(e.P99))
		if st.bestP99 == e.Idx {
			p99 = sGood.Bold(true).Render(sim.Ms(e.P99))
		}
		line := pos + fit(name, nameW) + bar(fr, barW, c) + " " +
			lipgloss.PlaceHorizontal(9, lipgloss.Right, rate) + lipgloss.PlaceHorizontal(11, lipgloss.Right, p99)
		if showRush {
			rush := sDim.Render("–")
			if n := len(e.Rushes); n > 0 {
				rush = sText.Render(sim.Dur(e.Rushes[n-1].Took))
				if st.bestRush == e.Idx {
					rush = sGood.Bold(true).Render(sim.Dur(e.Rushes[n-1].Took))
				}
			}
			if e.RushOn {
				rush = fg(cGold).Render(spin(f.frame) + " " + sim.Dur(e.RushFor))
			}
			line += lipgloss.PlaceHorizontal(12, lipgloss.Right, rush)
		}
		lines = append(lines, line)
	}
	room := ih - len(lines) - 1
	if room > 0 {
		lines = append(lines, section("event log", "", iw))
		lines = append(lines, eventLines(s, iw, room)...)
	}
	return box(sBold.Render("STANDINGS"), "", lines, w, h, cFaint)
}

func eventsBox(s sim.Snapshot, w, h int) string {
	if h < 3 {
		return strings.TrimSuffix(strings.Repeat(strings.Repeat(" ", w)+"\n", max(0, h)), "\n")
	}
	return box(sBold.Render("EVENT LOG"), "", eventLines(s, w-4, h-2), w, h, cFaint)
}

func eventLines(s sim.Snapshot, w, n int) []string {
	evs := s.Events
	if len(evs) > n {
		evs = evs[len(evs)-n:]
	}
	var out []string
	for i, ev := range evs {
		t := sFaint.Render(ev.At.Format("15:04:05") + " ")
		who := ""
		if ev.Engine >= 0 && ev.Engine < len(s.Engines) {
			e := s.Engines[ev.Engine]
			who = fg(engineColor(e.Name, e.Idx)).Bold(true).Render(e.Label) + " "
		} else {
			who = fg(cAccent).Render("» ")
		}
		ts := sText
		switch {
		case ev.Bad:
			ts = sBad
		case ev.Good:
			ts = sGood
		}
		if i == len(evs)-1 {
			ts = ts.Bold(true)
		}
		out = append(out, fit(t+who+ts.Render(ev.Text), w))
	}
	return out
}
