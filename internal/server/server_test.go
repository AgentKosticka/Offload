package server

import (
	"context"
	"io"
	"net"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/wire"
	"os"
	"testing"
	"time"
)

type mock struct{ wait bool }

func (m mock) Cleanup(string) error { return nil }
func (m mock) Run(ctx context.Context, id, src string, p model.Plan, out, errw io.Writer) (int, error) {
	if m.wait {
		<-ctx.Done()
		return 1, ctx.Err()
	}
	io.WriteString(out, "hello")
	io.WriteString(errw, "warning")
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
