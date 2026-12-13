package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/wire"
	"os"
	"sync"
	"testing"
	"time"
)

type mock struct{ wait bool }

func (m mock) Cleanup(string) error { return nil }
func (m mock) Run(ctx context.Context, id, src string, p model.Plan, ioOpts RunIO) (int, error) {
	if m.wait {
		<-ctx.Done()
		return 1, ctx.Err()
	}
	io.WriteString(ioOpts.Out, "hello")
	io.WriteString(ioOpts.Err, "warning")
	return 0, os.WriteFile(src+"/result", []byte("ok"), 0644)
}

var limits = Limits{2, 2, 1, 1, 30, 14}

func testServer(t *testing.T, r Runner) *Server {
	s, e := Open(t.TempDir(), limits, r)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}
func dial(t *testing.T, s *Server, req model.Request) *wire.Conn {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	a.SetDeadline(time.Now().Add(5 * time.Second))
	go s.Serve(b)
	c := wire.New(a, a)
	if e := c.Read(&model.Event{}); e != nil {
		t.Fatal(e)
	}
	if e := c.Send(req); e != nil {
		t.Fatal(e)
	}
	return c
}
func read(t *testing.T, c *wire.Conn) model.Event {
	t.Helper()
	var ev model.Event
	if e := c.Read(&ev); e != nil {
		t.Fatal(e)
	}
	return ev
}
func request() model.Request {
	return model.Request{Op: "run", Workspace: "fixture", Plan: model.Plan{API: model.API, Environment: model.Environment{Image: "test"}, Steps: []model.Step{{Argv: []string{"true"}}}, Artifacts: []model.Artifact{{From: "result", To: "result"}}}}
}
func submit(t *testing.T, s *Server) (*wire.Conn, string) {
	c := dial(t, s, request())
	ev := read(t, c)
	if ev.Kind != "need" {
		t.Fatal(ev)
	}
	if e := c.Upload(nil, nil); e != nil {
		t.Fatal(e)
	}
	if ev = read(t, c); ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	return c, ev.ID
}
func TestEndToEnd(t *testing.T) {
	s := testServer(t, mock{})
	c, id := submit(t, s)
	var text string
	for {
		ev := read(t, c)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" || ev.Kind == "stderr" {
			text += ev.Text
		}
	}
	if text != "hellowarning" {
		t.Fatal(text)
	}
	c = dial(t, s, model.Request{Op: "fetch-delta", ID: id})
	ev := read(t, c)
	if len(ev.Files) != 1 {
		t.Fatal(ev)
	}
	c.Send([]string{"result"})
	r, _ := os.OpenRoot(t.TempDir())
	defer r.Close()
	if e := c.Receive(r, ev.Files, false); e != nil {
		t.Fatal(e)
	}
	got, _ := r.ReadFile("result")
	if string(got) != "ok" {
		t.Fatal(string(got))
	}
}
func TestLockCancelReconnect(t *testing.T) {
	s := testServer(t, mock{true})
	c, id := submit(t, s)
	c.W.(net.Conn).Close()
	if ev := read(t, dial(t, s, request())); ev.Kind != "error" {
		t.Fatal("second modifying job allowed")
	}
	if ev := read(t, dial(t, s, model.Request{Op: "cancel", ID: id})); ev.Kind != "done" {
		t.Fatal(ev)
	}
	c = dial(t, s, model.Request{Op: "logs", ID: id})
	for {
		ev := read(t, c)
		if ev.Kind == "done" {
			if ev.Code != 130 {
				t.Fatal(ev)
			}
			break
		}
	}
}
func TestRecoveryAndLimits(t *testing.T) {
	s := testServer(t, mock{})
	if _, e := s.db.Exec("INSERT INTO jobs VALUES ('a','b','running',1,-1,'')"); e != nil {
		t.Fatal(e)
	}
	s.db.Close()
	r, e := Open(s.base, limits, mock{})
	if e != nil {
		t.Fatal(e)
	}
	defer r.db.Close()
	j, e := r.job("a")
	if e != nil || j.Exit != 125 {
		t.Fatal(j, e)
	}
	q := request()
	q.Plan.Resources.CPUs = 3
	if ev := read(t, dial(t, r, q)); ev.Kind != "error" {
		t.Fatal(ev)
	}
}

func TestHelloIncludesRemoteShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	s := testServer(t, mock{})
	client, server := net.Pipe()
	defer client.Close()
	go s.Serve(server)
	var hello model.Event
	if err := wire.New(client, client).Read(&hello); err != nil {
		t.Fatal(err)
	}
	var caps struct {
		Shell string `json:"shell"`
	}
	if err := json.Unmarshal(hello.Data, &caps); err != nil {
		t.Fatal(err)
	}
	if caps.Shell != "/bin/zsh" {
		t.Fatalf("reported shell %q, want remote SHELL", caps.Shell)
	}
	if remoteShell() != "/bin/zsh" {
		t.Fatalf("remoteShell() = %q", remoteShell())
	}
}

func TestRemoteShellUsesSafeFallback(t *testing.T) {
	for _, value := range []string{"", "bash -c bad", "not-absolute"} {
		t.Setenv("SHELL", value)
		if got := remoteShell(); got != "/bin/sh" {
			t.Fatalf("SHELL=%q produced %q", value, got)
		}
	}
}

type streamMock struct {
	resized chan string
}

func (m streamMock) Cleanup(string) error { return nil }
func (m streamMock) Run(ctx context.Context, id, src string, p model.Plan, ioOpts RunIO) (int, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return 125, err
	}
	ioOpts.Attach(pw, func(r, c uint16) {
		select {
		case m.resized <- string([]byte{byte(r), byte(c)}):
		default:
		}
	}, ioOpts.PTY)
	var b []byte
	if ioOpts.PTY {
		for {
			var one [1]byte
			if _, err = io.ReadFull(pr, one[:]); err != nil {
				break
			}
			b = append(b, one[0])
			if one[0] == 4 {
				break
			}
		}
		_ = pw.Close()
	} else {
		b, err = io.ReadAll(pr)
	}
	ioOpts.Detach()
	_ = pr.Close()
	if err != nil {
		return 125, err
	}
	_, _ = ioOpts.Out.Write(b)
	_, _ = io.WriteString(ioOpts.Err, "done-err")
	return 0, nil
}

func TestStreamStdinAndResize(t *testing.T) {
	resized := make(chan string, 4)
	s := testServer(t, streamMock{resized: resized})
	q := request()
	q.PTY = true
	q.Stdin = true
	q.Rows, q.Cols = 24, 80
	c := dial(t, s, q)
	if ev := read(t, c); ev.Kind != "need" {
		t.Fatal(ev)
	}
	if e := c.Upload(nil, nil); e != nil {
		t.Fatal(e)
	}
	ev := read(t, c)
	if ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	if e := c.Send(model.Event{Kind: "resize", Rows: 40, Cols: 120}); e != nil {
		t.Fatal(e)
	}
	if e := c.Send(model.Event{Kind: "stdin", Text: "hello pty\n"}); e != nil {
		t.Fatal(e)
	}
	if got := <-resized; got != string([]byte{40, 120}) {
		t.Fatalf("got resize %v", []byte(got))
	}
	_ = c.Send(model.Event{Kind: "eof"})
	var ptyInput string
	for {
		ev := read(t, c)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" {
			ptyInput += ev.Text
		}
	}
	if ptyInput != "hello pty\n\x04" {
		t.Fatalf("PTY EOF/input mismatch: %q", ptyInput)
	}

	// Non-PTY stdin + stderr + eof round-trip.
	s2 := testServer(t, streamMock{resized: make(chan string, 4)})
	q2 := request()
	q2.Stdin = true
	c2 := dial(t, s2, q2)
	if ev := read(t, c2); ev.Kind != "need" {
		t.Fatal(ev)
	}
	_ = c2.Upload(nil, nil)
	if ev := read(t, c2); ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	_ = c2.Send(model.Event{Kind: "stdin", Text: "input-line\n"})
	_ = c2.Send(model.Event{Kind: "eof"})
	var outText, errText string
	for {
		ev := read(t, c2)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" {
			outText += ev.Text
		} else if ev.Kind == "stderr" {
			errText += ev.Text
		}
	}
	if outText != "input-line\n" || errText != "done-err" {
		t.Fatalf("got out=%q err=%q", outText, errText)
	}
}

type testWriteCloser struct{ bytes.Buffer }

func (testWriteCloser) Close() error { return nil }

type shortWriter struct{ bytes.Buffer }

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return w.Buffer.Write(p)
}

func TestJobIOOrderingEOFAndShortWrites(t *testing.T) {
	var w testWriteCloser
	ioState := &jobIO{pty: true}
	ioState.Attach(&w, nil, true)
	if err := ioState.write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := ioState.closeInput(); err != nil {
		t.Fatal(err)
	}
	if got := w.String(); got != "hello\x04" {
		t.Fatalf("got %q", got)
	}
	if err := ioState.write([]byte("late")); err == nil {
		t.Fatal("accepted input after EOF")
	}

	var buffered testWriteCloser
	pending := &jobIO{pty: true}
	if err := pending.write([]byte("before attach")); err != nil {
		t.Fatal(err)
	}
	pending.Attach(&buffered, nil, true)
	if got := buffered.String(); got != "before attach" {
		t.Fatalf("pending input reordered or lost: %q", got)
	}

	var partial shortWriter
	if err := writeAll(&partial, []byte("partial write")); err != nil {
		t.Fatal(err)
	}
	if partial.String() != "partial write" {
		t.Fatalf("short writes lost data: %q", partial.String())
	}
}

func TestDisconnectClosesAttachedInput(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	runner := disconnectInputRunner{started: started, finished: finished}
	s := testServer(t, runner)
	q := request()
	q.Stdin = true
	c := dial(t, s, q)
	if ev := read(t, c); ev.Kind != "need" {
		t.Fatal(ev)
	}
	if err := c.Upload(nil, nil); err != nil {
		t.Fatal(err)
	}
	ev := read(t, c)
	if ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	id := ev.ID
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}
	_ = c.W.(net.Conn).Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("server left stdin open after client disconnect")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, err := s.job(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Exit >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not finalize disconnected job")
		}
		time.Sleep(time.Millisecond)
	}
}

type disconnectInputRunner struct{ started, finished chan struct{} }

func (r disconnectInputRunner) Cleanup(string) error { return nil }
func (r disconnectInputRunner) Run(ctx context.Context, id, src string, p model.Plan, ioOpts RunIO) (int, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return 125, err
	}
	ioOpts.Attach(pw, nil, false)
	close(r.started)
	_, err = io.ReadAll(pr)
	_ = pr.Close()
	ioOpts.Detach()
	close(r.finished)
	return 0, err
}

type byteOutputRunner struct{}

func (byteOutputRunner) Cleanup(string) error { return nil }
func (byteOutputRunner) Run(ctx context.Context, id, src string, p model.Plan, ioOpts RunIO) (int, error) {
	_, _ = ioOpts.Out.Write([]byte{0xe2})
	_, _ = ioOpts.Out.Write([]byte{0x82, 0xac, 0xff})
	return 0, nil
}

func TestOutputPreservesPartialAndNonUTF8Bytes(t *testing.T) {
	s := testServer(t, byteOutputRunner{})
	c, _ := submit(t, s)
	var got []byte
	for {
		ev := read(t, c)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" {
			if len(ev.Bytes) > 0 {
				got = append(got, ev.Bytes...)
			} else {
				got = append(got, ev.Text...)
			}
		}
	}
	if !bytes.Equal(got, []byte{0xe2, 0x82, 0xac, 0xff}) {
		t.Fatalf("output bytes changed: %v", got)
	}
}

func TestLogStreamLimit(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	mu := &sync.Mutex{}
	n := maxJobLogBytes
	w := logStream{kind: "stdout", mu: mu, f: f, size: &n}
	if _, err := w.Write([]byte("excess")); err == nil {
		t.Fatal("accepted bytes beyond the per-job log limit")
	}
}

func TestDockerPTY(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
args="$*"
if printf '%s' "$args" | grep -q -- '-t'; then
  test -t 0 && test -t 1 || exit 41
  IFS= read -r line
  stty size
  printf 'pty:%s:%s\n' "$args" "$line"
else
  IFS= read -r line
  printf 'out:%s\n' "$line"
  printf 'err:%s\n' "$line" >&2
fi
`
	if err := os.WriteFile(bin+"/docker", []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	s := testServer(t, Docker{Base: t.TempDir()})
	q := request()
	q.PTY = true
	q.Stdin = true
	q.Term = "xterm-256color"
	q.Rows, q.Cols = 33, 111
	c := dial(t, s, q)
	if ev := read(t, c); ev.Kind != "need" {
		t.Fatal(ev)
	}
	_ = c.Upload(nil, nil)
	if ev := read(t, c); ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	_ = c.Send(model.Event{Kind: "resize", Rows: 45, Cols: 121})
	_ = c.Send(model.Event{Kind: "stdin", Text: "hello\n"})
	var out string
	for {
		ev := read(t, c)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" {
			out += ev.Text
		}
	}
	if !containsAll(out, "45 121", "--env TERM=xterm-256color", ":hello") {
		t.Fatalf("unexpected pty output %q", out)
	}

	// Verify non-PTY mode preserves separate stdout, stderr, and stdin streaming.
	q2 := request()
	q2.Stdin = true
	c2 := dial(t, s, q2)
	if ev := read(t, c2); ev.Kind != "need" {
		t.Fatal(ev)
	}
	_ = c2.Upload(nil, nil)
	if ev := read(t, c2); ev.Kind != "accepted" {
		t.Fatal(ev)
	}
	_ = c2.Send(model.Event{Kind: "stdin", Text: "plain-in\n"})
	_ = c2.Send(model.Event{Kind: "eof"})
	var stdout, stderr string
	for {
		ev := read(t, c2)
		if ev.Kind == "done" {
			if ev.Code != 0 {
				t.Fatal(ev)
			}
			break
		}
		if ev.Kind == "stdout" {
			stdout += ev.Text
		} else if ev.Kind == "stderr" {
			stderr += ev.Text
		}
	}
	if stdout != "out:plain-in\n" || stderr != "err:plain-in\n" {
		t.Fatalf("got stdout=%q stderr=%q", stdout, stderr)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
