package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"offload.dev/offload/internal/model"
)

// Watch is the only full-screen view. Leave raw mode before following the
// selected job so logs, signals and process exit codes keep their normal path.
func (r *Renderer) Watch(server string, load func(context.Context) ([]model.Job, error)) (string, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &monitor{server: server, width: r.width(), height: 24}
	p := tea.NewProgram(m, append(r.programOptions(), tea.WithContext(ctx))...)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			jobs, err := load(ctx)
			p.Send(snapshot{jobs, err})
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()
	_, err := p.Run()
	cancel()
	<-stopped
	if err != nil {
		return "", err
	}
	return m.follow, m.err
}

type snapshot struct {
	jobs []model.Job
	err  error
}
type monitor struct {
	server, follow        string
	jobs                  []model.Job
	err                   error
	width, height, cursor int
	updated               time.Time
}

func (m *monitor) Init() tea.Cmd { return nil }
func (m *monitor) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case snapshot:
		if msg.err != nil {
			m.err = msg.err
			return m, tea.Quit
		}
		if len(m.jobs) > 0 {
			id := m.jobs[m.cursor].ID
			for i, j := range msg.jobs {
				if j.ID == id {
					m.cursor = i
					break
				}
			}
		}
		m.jobs, m.updated = msg.jobs, time.Now()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc", "ctrl+c", "q":
			return m, tea.Quit
		case "up", "k":
			m.cursor--
		case "down", "j":
			m.cursor++
		case "enter":
			if len(m.jobs) > 0 {
				m.follow = m.jobs[m.cursor].ID
				return m, tea.Quit
			}
		}
	}
	m.cursor = max(0, min(m.cursor, len(m.jobs)-1))
	return m, nil
}

func (m *monitor) View() tea.View {
	rows := []string{heading("Jobs · " + m.server), "", "  Connecting…"}
	if !m.updated.IsZero() {
		rows[2] = muted.Render(fmt.Sprintf("  %d jobs  ·  updated %s", len(m.jobs), m.updated.Format("15:04:05")))
	}
	if len(m.jobs) > 0 {
		count := max(1, m.height-9)
		first := max(0, m.cursor-count+1)
		for i := first; i < min(len(m.jobs), first+count); i++ {
			j := m.jobs[i]
			mark := "  "
			if i == m.cursor {
				mark = accent.Render("› ")
			}
			rows = append(rows, fmt.Sprintf("  %s%-24s  %s  %s", mark, line(j.ID), state(j.State), muted.Render(j.Created.Local().Format("Jan 02 15:04"))))
		}
		j := m.jobs[m.cursor]
		rows = append(rows, "", "  Workspace  "+line(j.Workspace)+"  ·  Exit  "+jobExit(j))
		if j.Error != "" {
			rows = append(rows, "  "+bad.Render(line(j.Error)))
		}
	}
	rows = append(rows, "", muted.Render("  ↑↓ Select   Enter Follow logs   q Close"))
	for i, s := range rows {
		rows[i] = ansi.Truncate(s, max(1, m.width-1), "…")
	}
	v := tea.NewView(strings.Join(rows, "\n"))
	v.AltScreen = true
	return v
}
