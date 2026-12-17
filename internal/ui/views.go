package ui

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/x/ansi"

	"offload.dev/offload/internal/model"
)

func (r *Renderer) grid(headers []string, rows [][]string) string {
	if len(rows) == 0 {
		return muted.Render("  No entries")
	}
	t := table.New().BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderColumn(false).BorderHeader(false).Width(max(32, r.width())).FitContent().
		StyleFunc(func(row, col int) lipgloss.Style {
			style := lipgloss.NewStyle()
			switch {
			case row == table.HeaderRow:
				style = muted.Bold(true)
			case col == 0:
				style = bold
			}
			return style.PaddingLeft(2)
		})
	if len(headers) > 0 {
		t.Headers(headers...)
	}
	return t.Rows(rows...).String()
}

func (r *Renderer) Help(f *flag.FlagSet, topic string, commands [][]string, examples string) string {
	if topic != "" {
		if len(commands) == 1 {
			return r.paint(heading(topic+" help") + "\n\n  " + commands[0][1] + "\n  " + accent.Render("Usage") + "  " + commands[0][0] + "\n\n  " + muted.Render("Run offload --help for global options."))
		}
		text := heading(topic+" <command> [arguments]") + "\n\n" + r.grid([]string{"COMMAND", "DESCRIPTION"}, commands)
		if examples != "" {
			text += "\n\n  " + strings.ReplaceAll(examples, "\n", "\n  ")
		}
		return r.paint(text + "\n  " + muted.Render("Run offload --help for global options."))
	}
	commands = [][]string{
		{"setup [user@host]", "Connect a server"},
		{"server · config · doctor", "Manage connections and check the server"},
		{"permissions", "List, revoke or reset project approvals"},
		{"init · extension", "Configure a project or manage extensions"},
		{"[plan] ACTION", "Preview or run an extension action"},
		{"[plan] -- COMMAND [ARG…]", "Preview or run a command in a worker"},
		{"jobs · logs · cancel · fetch", "Inspect jobs and retrieve artifacts"},
		{"workspace · cache", "Manage remote storage"},
		{"version", "Show CLI and protocol versions"},
	}
	text := heading("Remote execution over SSH") + "\n\n" + r.grid([]string{"offload [options]", ""}, commands)
	var rows [][]string
	f.VisitAll(func(v *flag.Flag) {
		name, usage := flag.UnquoteUsage(v)
		rows = append(rows, []string{strings.TrimSpace("--" + v.Name + " " + name), usage})
	})
	return r.paint(text + "\n\n" + r.grid([]string{"OPTIONS", ""}, rows))
}

func (r *Renderer) Servers(servers map[string]string, def string) error {
	return r.Result(servers, func() string {
		var rows [][]string
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			mark := ""
			if name == def {
				mark = good.Render("● Default")
			}
			rows = append(rows, []string{line(name), line(servers[name]), mark})
		}
		if len(rows) == 0 {
			return heading("Servers") + "\n\n  No servers yet. Run " + accent.Render("offload setup") + " to connect."
		}
		return heading("Servers") + "\n\n" + r.grid([]string{"NAME", "DESTINATION", ""}, rows)
	})
}

// Display handles records (including server capabilities and extension
// metadata) and simple lists. Keep new fields visible as the protocol grows.
func (r *Renderer) Display(title string, value any) error {
	return r.Result(value, func() string {
		var v any
		decoder := json.NewDecoder(strings.NewReader(string(model.JSON(value))))
		decoder.UseNumber()
		if err := decoder.Decode(&v); err != nil {
			return clean(err.Error())
		}
		var rows [][]string
		var add func(string, any)
		add = func(key string, v any) {
			switch x := v.(type) {
			case map[string]any:
				for _, k := range slices.Sorted(maps.Keys(x)) {
					name := line(k)
					if key != "" {
						name = key + " · " + name
					}
					add(name, x[k])
				}
			case []any:
				for _, item := range x {
					add(key, item)
				}
			case nil:
			default:
				text := clean(fmt.Sprint(x))
				if text == "" {
					text = muted.Render("—")
				}
				if key == "" {
					rows = append(rows, []string{text})
				} else {
					rows = append(rows, []string{key, text})
				}
			}
		}
		add("", v)
		return heading(title) + "\n\n" + r.grid(nil, rows)
	})
}

func (r *Renderer) Doctor(name string, data json.RawMessage) error {
	return r.Result(data, func() string {
		var caps struct {
			Arch, Version string
			Delta, PTY    bool
			Limits        struct{ CPUs, Memory, Slots, Budget, Days, Logs int }
		}
		if err := json.Unmarshal(data, &caps); err != nil {
			return clean(string(data))
		}
		rows := [][]string{{"Connection", good.Render("● Ready")}, {"Version", line(caps.Version)}, {"Architecture", line(caps.Arch)}}
		l := caps.Limits
		if l.CPUs > 0 {
			rows = append(rows, []string{"Per job", fmt.Sprintf("%d CPU · %d GiB", l.CPUs, l.Memory)},
				[]string{"Concurrent jobs", strconv.Itoa(l.Slots)},
				[]string{"Storage budget", fmt.Sprintf("%d GiB", l.Budget)},
				[]string{"Retention", fmt.Sprintf("Workspaces %d days · Jobs %d days", l.Days, l.Logs)})
		}
		delta := "Unavailable"
		if caps.Delta {
			delta = "Enabled"
		}
		ptyStatus := "Unavailable"
		if caps.PTY {
			ptyStatus = "Enabled"
		}
		rows = append(rows, []string{"Delta downloads", delta}, []string{"Interactive PTY", ptyStatus})
		return heading("Server · "+name) + "\n\n" + r.grid(nil, rows)
	})
}

func state(s string) string {
	switch s {
	case "succeeded":
		return good.Render(s)
	case "failed":
		return bad.Render(s)
	case "cancelled", "queued":
		return warn.Render(s)
	default:
		return accent.Render(line(s))
	}
}
func jobExit(j model.Job) string {
	if j.Exit < 0 {
		return "—"
	}
	return strconv.Itoa(j.Exit)
}
func (r *Renderer) Jobs(data json.RawMessage) error {
	return r.Result(data, func() string {
		var jobs []model.Job
		if err := json.Unmarshal(data, &jobs); err != nil {
			return clean(string(data))
		}
		var rows [][]string
		wide := r.width() >= 94
		for _, j := range jobs {
			row := []string{line(j.ID), state(j.State), jobExit(j), j.Created.Local().Format("Jan 02 15:04")}
			if wide {
				row = append(row, line(j.Workspace))
			}
			rows = append(rows, row)
		}
		headers := []string{"JOB", "STATE", "EXIT", "CREATED"}
		if wide {
			headers = append(headers, "WORKSPACE")
		}
		return heading("Jobs") + "\n\n" + r.grid(headers, rows) + "\n\n  " + muted.Render("offload jobs --watch  ·  offload logs JOB_ID")
	})
}

func resources(p model.Plan) string {
	var parts []string
	if p.Resources.CPUs > 0 {
		parts = append(parts, fmt.Sprintf("%d CPU", p.Resources.CPUs))
	}
	if p.Resources.Memory != "" {
		parts = append(parts, line(p.Resources.Memory))
	}
	if p.Resources.Timeout != "" {
		parts = append(parts, line(p.Resources.Timeout)+" timeout")
	}
	if len(parts) == 0 {
		return "Server defaults"
	}
	return strings.Join(parts, " · ")
}

func planRows(q model.Request) [][]string {
	p := q.Plan
	rows := [][]string{{"Workspace", line(q.Workspace)}}
	if p.Extension != "" {
		rows = append(rows, []string{"Extension", line(p.Extension)})
	}
	return append(rows, []string{"Image", line(p.Environment.Image)}, []string{"Resources", resources(p)}, []string{"Network", line(p.Network)})
}

func (r *Renderer) Run(server, action string, q model.Request) {
	if !r.Rich {
		r.Event(model.Event{Kind: "workspace", ID: q.Workspace, Text: server + " " + q.Plan.Environment.Image + " network=" + q.Plan.Network})
		return
	}
	r.Header(action)
	rows := append([][]string{{"Server", line(server)}}, planRows(q)...)
	fmt.Fprintln(r.err, r.paint(r.grid(nil, rows)+"\n"))
}

func (r *Renderer) Plan(q model.Request) error {
	return r.Result(q, func() string {
		rows := planRows(q)
		p := q.Plan
		for _, k := range slices.Sorted(maps.Keys(p.Environment.Env)) {
			rows = append(rows, []string{"Environment", k + "=" + strconv.Quote(p.Environment.Env[k])})
		}
		for i, s := range p.Steps {
			label := fmt.Sprintf("Step %d", i+1)
			args := make([]string, len(s.Argv))
			for i, arg := range s.Argv {
				args[i] = arg
				if arg == "" || strings.ContainsAny(arg, " \t\n\r\"'\\`$;&|<>()*?") || clean(arg) != arg {
					args[i] = strconv.Quote(arg)
				}
			}
			cmd := strings.Join(args, " ")
			if s.Name != "" {
				label += " · " + line(s.Name)
			}
			if s.Dir != "" {
				cmd += " in " + strconv.Quote(s.Dir)
			}
			if s.AllowFailure {
				cmd += " (failure allowed)"
			}
			rows = append(rows, []string{label, cmd})
		}
		for _, a := range p.Artifacts {
			rows = append(rows, []string{"Artifact", line(a.From) + " → " + line(a.To)})
		}
		for _, c := range p.Caches {
			rows = append(rows, []string{"Cache", line(c.ID + " → " + c.Path + " " + c.Key)})
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n\n%s\n\n  %s", heading("Execution plan"), r.grid(nil, rows), accent.Render("Workspace · "+fileCount(len(q.Files))))
		wrapAt := max(12, r.width()-14)
		for _, f := range q.Files {
			path := line(f.Path)
			if f.Link != "" {
				path += " → " + line(f.Link)
			}
			fmt.Fprintf(&b, "\n  %s  %s", muted.Render(fmt.Sprintf("%9s", ByteSize(f.Size))), ansi.Hardwrap(path, wrapAt, true))
		}
		return b.String()
	})
}
