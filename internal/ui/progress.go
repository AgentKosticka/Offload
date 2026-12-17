package ui

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/spinner"
	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"

	"offload.dev/offload/internal/model"
)

// Start owns a single temporary stderr line. No terminal input, raw mode or
// signal handler is needed for progress. Stop joins the writer before a prompt,
// another phase or the first byte of job output.
func (r *Renderer) Start(label string, total int64) func(int64) {
	r.Stop()
	if !r.terminal || r.streaming {
		return nil
	}
	var count atomic.Int64
	stop, done := make(chan struct{}), make(chan struct{})
	r.stop = func() { close(stop); <-done }
	start := time.Now()
	label = line(label)
	go func() {
		defer close(done)
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		visible := false
		spin := spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(accent))
		bar := progress.New(progress.WithColors(cyan), progress.WithFillCharacters('━', '─'))
		for {
			select {
			case <-stop:
				if visible {
					fmt.Fprint(r.err, "\r\x1b[2K")
				}
				return
			case now := <-ticker.C:
				w := r.width() - 1
				if w < 16 {
					continue
				}
				spin, _ = spin.Update(spinner.TickMsg{})
				status := fmt.Sprintf("  %s %s  %s", spin.View(), label, muted.Render(now.Sub(start).Round(100*time.Millisecond).String()))
				if total > 0 {
					bar.SetWidth(min(28, max(8, w-ansi.StringWidth(status)-2)))
					status += "  " + bar.ViewAs(float64(count.Load())/float64(total))
				}
				fmt.Fprint(r.err, "\r\x1b[2K", r.paint(ansi.Truncate(status, w, "…")))
				visible = true
			}
		}
	}()
	return func(n int64) { count.Add(n) }
}

func (r *Renderer) Stop() {
	if r.stop != nil {
		r.stop()
		r.stop = nil
	}
}

func (r *Renderer) Stream(newline bool) {
	if !r.Rich {
		return
	}
	r.Stop()
	r.streaming = true
	r.partial = !newline
}

func fileCount(count int) string {
	if count == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", count)
}

// Phase reports build progress to editors and plain terminals as well as TTYs.
func (r *Renderer) Phase(label string, total int64) func(int64) {
	if r.JSON && !r.StreamProgress {
		return nil
	}
	r.Stop()
	if !r.terminal || r.JSON {
		r.Event(model.Event{Kind: "progress", Text: label})
		return nil
	}
	return r.Start(label, total)
}

func ByteSize(size int64) string {
	if size < 1024 {
		return fmt.Sprintf("%d bytes", size)
	}
	return fmt.Sprintf("%s [%d bytes]", humanize.IBytes(uint64(size)), size)
}

func (r *Renderer) transfer(count int, size int64) string {
	if !r.Rich {
		return fmt.Sprintf("%d files, %s", count, ByteSize(size))
	}
	return fileCount(count) + " · " + ByteSize(size)
}

func (r *Renderer) Accepted(e model.Event, count int, size int64, elapsed time.Duration) {
	r.Stop()
	e.Text = r.transfer(count, size) + " in " + elapsed.Round(time.Millisecond).String()
	r.Event(e)
}

func (r *Renderer) Finish(e model.Event, elapsed time.Duration, replay bool) {
	if !r.Rich {
		if r.JSON || e.Text != "" {
			r.Event(e)
		}
		return
	}
	r.Stop()
	if r.partial {
		fmt.Fprintln(r.err)
	}
	r.streaming, r.partial = false, false
	text := "Job completed"
	if e.Code != 0 {
		text = fmt.Sprintf("Exited %d", e.Code)
	}
	if replay {
		text += "  ·  " + line(e.ID)
	} else {
		text += "  ·  " + elapsed.Round(time.Millisecond).String()
	}
	if e.Text != "" {
		text += "  ·  " + clean(e.Text)
	}
	if e.Code != 0 {
		fmt.Fprintln(r.err, r.paint("  "+bad.Render("✗")+" "+text))
		return
	}
	r.Success(text)
}

func (r *Renderer) Downloaded(id string, files []model.File, size int64) {
	r.Stop()
	r.Event(model.Event{Kind: "downloaded", ID: id, Text: r.transfer(len(files), size)})
	if !r.Rich {
		return
	}
	for _, f := range files {
		fmt.Fprintln(r.err, r.paint("    "+line(f.Path)+"  "+muted.Render(ByteSize(f.Size))))
	}
}

func (r *Renderer) Stage(label string) func() {
	if !r.Rich {
		return func() {}
	}
	r.Notice(label)
	start := time.Now()
	return func() {
		r.Success(strings.TrimSpace(label) + "  ·  " + time.Since(start).Round(time.Millisecond).String())
	}
}
