// Package ui owns the client terminal. It never writes to the SSH protocol
// stream and never interprets bytes produced by a job.
package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"offload.dev/offload/internal/model"
)

type Options struct {
	StreamProgress              bool
	Mode                        string
	JSON, Quiet, NonInteractive bool
}

type Renderer struct {
	Options
	Rich, Interactive  bool
	terminal, color    bool
	out, err           io.Writer
	stop               func()
	streaming, partial bool
}

func New(opts Options) (*Renderer, error) {
	tty := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) && term.IsTerminal(os.Stderr.Fd()) && os.Getenv("TERM") != "dumb"
	ci := strings.ToLower(os.Getenv("CI"))
	return resolve(opts, tty, ci != "" && ci != "false" && ci != "0", os.Getenv("NO_COLOR") != "")
}

func resolve(opts Options, tty, ci, noColor bool) (*Renderer, error) {
	if opts.Mode == "" {
		opts.Mode = "auto"
	}
	if opts.Mode != "auto" && opts.Mode != "plain" && opts.Mode != "rich" {
		return nil, fmt.Errorf("unknown UI mode %q (choose auto, plain or rich)", opts.Mode)
	}
	opts.NonInteractive = opts.NonInteractive || ci
	rich := !opts.JSON && !opts.Quiet && (opts.Mode == "rich" || opts.Mode == "auto" && tty && !ci)
	return &Renderer{
		Options: opts, Rich: rich, Interactive: rich && tty && !opts.NonInteractive,
		terminal: rich && tty && !ci, color: rich && tty && !noColor,
		out: os.Stdout, err: os.Stderr,
	}, nil
}

// Use the terminal's own palette on both light and dark backgrounds.
var (
	cyan   = lipgloss.Color("6")
	accent = lipgloss.NewStyle().Foreground(cyan).Bold(true)
	good   = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	warn   = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	bad    = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	muted  = lipgloss.NewStyle().Faint(true)
	bold   = lipgloss.NewStyle().Bold(true)
)

// Escape control characters in untrusted labels, errors and permission text.
// Preserve newlines in review text so the entire document remains readable.
func clean(s string) string {
	return strings.Map(func(c rune) rune {
		if c != '\n' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c)) {
			return '�'
		}
		return c
	}, s)
}

func line(s string) string { return strings.ReplaceAll(clean(s), "\n", " ") }
func heading(title string) string {
	return "  " + accent.Render("◆ OFFLOAD") + "  " + muted.Render("/") + "  " + bold.Render(line(title))
}
func (r *Renderer) paint(s string) string {
	if !r.color {
		return ansi.Strip(s)
	}
	return s
}
func (r *Renderer) width() int {
	if r.terminal {
		if w, _, err := term.GetSize(os.Stderr.Fd()); err == nil && w > 0 {
			return min(w, 120)
		}
	}
	return 88
}
func (r *Renderer) Header(title string) {
	if r.Rich {
		fmt.Fprintln(r.err, r.paint(heading(title)+"\n"))
	}
}
func (r *Renderer) Success(text string) {
	if r.Rich {
		fmt.Fprintln(r.err, r.paint("  "+good.Render("✓")+" "+clean(text)))
	}
}
func (r *Renderer) Notice(text string) {
	if r.Rich {
		fmt.Fprintln(r.err, r.paint("  "+accent.Render("›")+" "+clean(text)))
	}
}
func (r *Renderer) Failure(err error) error {
	if r == nil || !r.Rich {
		return fmt.Errorf("offload: %w", err)
	}
	return fmt.Errorf("%s", r.paint("  "+bad.Render("✗ Offload")+"  "+strings.ReplaceAll(clean(err.Error()), "\n", "\n    ")))
}

// Result retains the indented JSON used by administrative and plan commands.
// The human view is evaluated only when selected.
func (r *Renderer) Result(value any, view func() string) error {
	if r.Rich {
		fmt.Fprintln(r.out, r.paint(view()))
		return nil
	}
	b, err := json.MarshalIndent(value, "", "  ")
	if err == nil {
		fmt.Fprintln(r.out, string(b))
	}
	return err
}

func (r *Renderer) Event(e model.Event) {
	if r.JSON {
		fmt.Fprintln(r.out, string(model.JSON(e)))
		return
	}
	if r.Quiet {
		return
	}
	if !r.Rich {
		fmt.Fprintln(r.err, strings.TrimSpace(e.Kind+" "+e.ID+" "+e.Text))
		return
	}
	switch e.Kind {
	case "accepted":
		r.Success("Workspace synchronized  " + e.Text)
		r.Notice("Job  " + e.ID)
	case "downloaded":
		r.Success("Downloaded  " + e.Text)
	case "artifacts":
		r.Notice("Artifacts  " + e.Text)
	case "state":
		if !r.streaming {
			r.Stop()
			switch e.Text {
			case "running", "queued", "collecting":
				if r.terminal {
					r.Start(e.Text, 0)
				} else {
					r.Notice(e.Text)
				}
			case "succeeded", "failed", "cancelled": // Render the final exit code on done.
			default:
				r.Notice(e.ID + "  " + e.Text)
			}
		}
	default:
		r.Notice(strings.TrimSpace(e.Kind + " " + e.ID + " " + e.Text))
	}
}
