package ui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ryczek02/ticketbench-cli/internal/sim"
)

const fps = 10

type frameMsg time.Time

type doneMsg struct{ err error }

type stopMsg struct{}

type model struct {
	sim      *sim.Sim
	ctx      context.Context
	cancel   context.CancelFunc
	snap     sim.Snapshot
	f        frameState
	done     bool
	quitting bool
	err      error
}

func frame() tea.Cmd {
	return tea.Tick(time.Second/fps, func(t time.Time) tea.Msg { return frameMsg(t) })
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(frame(), func() tea.Msg { return doneMsg{m.sim.Run(m.ctx)} })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.f.w, m.f.h = msg.Width, msg.Height
	case frameMsg:
		m.f.frame++
		m.snap = m.sim.Snapshot()
		return m, frame()
	case doneMsg:
		m.err = msg.err
		m.snap = m.sim.Snapshot()
		if m.quitting || msg.err != nil {
			return m, tea.Quit
		}
		m.done = true
	case stopMsg:
		if m.done {
			return m, tea.Quit
		}
		m.quitting, m.f.quitting = true, true
		m.cancel()
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			if m.quitting || m.done {
				return m, tea.Quit
			}
			m.quitting, m.f.quitting = true, true
			m.cancel()
		case "q", "esc":
			if m.done {
				return m, tea.Quit
			}
			if !m.quitting {
				m.quitting, m.f.quitting = true, true
				m.cancel()
			}
		case " ", "p":
			m.sim.TogglePause()
		case "r":
			m.sim.Rush()
		case "m":
			m.sim.CycleMix()
		case "+", "=", "up":
			m.sim.ScaleUsers(true)
		case "-", "_", "down":
			m.sim.ScaleUsers(false)
		}
	}
	return m, nil
}

func (m *model) View() string {
	if m.f.w == 0 {
		return "starting…"
	}
	return render(m.snap, m.f)
}

// Run shows the dashboard until the simulation ends and the user leaves it,
// and returns the final snapshot.
func Run(ctx context.Context, s *sim.Sim) (sim.Snapshot, error) {
	// The program is not bound to ctx: on quit the model stops the
	// simulation first and leaves once Run has returned.
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := &model{sim: s, ctx: ctx, cancel: cancel, snap: s.Snapshot()}
	p := tea.NewProgram(m, tea.WithAltScreen())
	left := make(chan struct{})
	defer close(left)
	go func() {
		select {
		case <-parent.Done(): // SIGTERM or the like: stop as if q was pressed
			p.Send(stopMsg{})
		case <-left:
		}
	}()
	if _, err := p.Run(); err != nil {
		return s.Snapshot(), err
	}
	return s.Snapshot(), m.err
}
