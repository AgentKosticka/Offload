package ui

import (
	"bytes"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"offload.dev/offload/internal/model"
)

func TestModes(t *testing.T) {
	for _, tc := range []struct {
		opts                       Options
		tty, ci, rich, interactive bool
	}{
		{Options{}, true, false, true, true},
		{Options{}, false, false, false, false},
		{Options{}, true, true, false, false},
		{Options{Mode: "rich"}, false, false, true, false},
		{Options{Mode: "rich", Quiet: true}, true, false, false, false},
		{Options{Mode: "rich", JSON: true}, true, false, false, false},
		{Options{Mode: "plain"}, true, false, false, false},
		{Options{NonInteractive: true}, true, false, true, false},
	} {
		r, err := resolve(tc.opts, tc.tty, tc.ci, true)
		if err != nil || r.Rich != tc.rich || r.Interactive != tc.interactive || r.color || tc.ci && !r.NonInteractive {
			t.Errorf("%+v => %+v %v", tc, r, err)
		}
	}
}

func TestReviewAndPlan(t *testing.T) {
	r, _ := resolve(Options{Mode: "rich"}, false, false, false)
	var out bytes.Buffer
	r.out = &out
	q := model.Request{Plan: model.Plan{Environment: model.Environment{Image: "test"}, Steps: []model.Step{{Argv: []string{"echo", "one two"}, AllowFailure: true}}, Artifacts: []model.Artifact{{From: "src", To: "out"}}}, Files: []model.File{{Path: "path 1", Size: 2}, {Path: "link", Link: "dir/file"}, {Path: "bad\x1b[2Jname"}}}
	if err := r.Plan(q); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"path 1", "link → dir/file", "one two", "failure allowed", "src → out", "name"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Fatal("terminal controls in plan")
	}
}

func TestProgressStopsAtFirstLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := resolve(Options{}, true, false, true)
		var buf bytes.Buffer
		r.err = &buf
		count := r.Start("Transfer", 100)
		count(50)
		time.Sleep(260 * time.Millisecond)
		r.Stream(false)
		if !strings.Contains(buf.String(), "50%") || !strings.HasSuffix(buf.String(), "\r\x1b[2K") {
			t.Fatalf("%q", buf.String())
		}
		buf.Reset()
		r.Event(model.Event{Kind: "state", Text: "collecting"})
		if buf.Len() != 0 || r.stop != nil {
			t.Fatal("interleaved progress with logs")
		}
		r.Finish(model.Event{Code: 17}, time.Second, false)
		if !strings.HasPrefix(buf.String(), "\n  ✗") {
			t.Fatal(buf.String())
		}
	})
}

func TestMonitorKeepsSelection(t *testing.T) {
	m := &monitor{width: 80, height: 20}
	m.Update(snapshot{jobs: []model.Job{{ID: "a"}, {ID: "b"}}})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(snapshot{jobs: []model.Job{{ID: "new"}, {ID: "a"}, {ID: "b"}}})
	if m.cursor != 2 {
		t.Fatal(m.cursor)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.follow != "b" {
		t.Fatal(m.follow)
	}
	m.Update(snapshot{})
	if m.cursor != 0 {
		t.Fatal(m.cursor)
	}
}

func TestByteSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 bytes", 1023: "1023 bytes", 1536: "1.5 KiB [1536 bytes]", 2621440: "2.5 MiB [2621440 bytes]", 1610612736: "1.5 GiB [1610612736 bytes]"} {
		if got := ByteSize(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}
