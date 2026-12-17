// Package server owns persistent jobs and the remote execution boundary.
package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"net"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/wire"
	"offload.dev/offload/internal/workspace"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type RunIO struct {
	Out, Err io.Writer
	PTY      bool
	Stdin    bool
	Term     string
	Rows     uint16
	Cols     uint16
	Attach   func(in io.WriteCloser, resize func(rows, cols uint16), isPTY bool)
	Detach   func()
	Size     func() (uint16, uint16)
}

type Runner interface {
	Run(context.Context, string, string, model.Plan, RunIO) (int, error)
	Cleanup(string) error
}
type Limits struct{ CPUs, Memory, Slots, Budget, Days, Logs int }
type Server struct {
	providers  map[string]toolchain.Provider
	compilerMu sync.Mutex

	negotiating int
	base        string
	db          *sql.DB
	limits      Limits
	runner      Runner
	mu          sync.Mutex
	busy        map[string]bool
	active      map[string]context.CancelFunc
	wakers      map[string]chan struct{}
	slots       chan struct{}
}

type jobIO struct {
	mu      sync.Mutex
	writeMu sync.Mutex
	in      io.WriteCloser
	resize  func(uint16, uint16)
	pty     bool
	rows    uint16
	cols    uint16
	buf     []byte
	eof     bool
	closed  bool
}

func (j *jobIO) Attach(w io.WriteCloser, resize func(uint16, uint16), isPTY bool) {
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		_ = w.Close()
		return
	}
	j.in = w
	j.resize = resize
	j.pty = isPTY
	rows, cols := j.rows, j.cols
	pending := j.buf
	j.buf = nil
	eof := j.eof
	j.mu.Unlock()
	if resize != nil && rows > 0 && cols > 0 {
		resize(rows, cols)
	}
	if len(pending) > 0 {
		if e := writeAll(w, pending); e != nil {
			_ = w.Close()
		}
	}
	if eof && !isPTY {
		_ = w.Close()
	}
}

func (j *jobIO) Detach() {
	j.mu.Lock()
	j.in = nil
	j.resize = nil
	j.mu.Unlock()
}

func (j *jobIO) Size() (uint16, uint16) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.rows, j.cols
}

func (j *jobIO) Close() {
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	j.mu.Lock()
	j.closed = true
	w := j.in
	isPTY := j.pty
	j.in = nil
	j.resize = nil
	j.buf = nil
	j.mu.Unlock()
	if w != nil && !isPTY {
		_ = w.Close()
	}
}

func (j *jobIO) write(p []byte) error {
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	j.mu.Lock()
	if j.closed || j.eof {
		j.mu.Unlock()
		return errors.New("stdin is closed")
	}
	w := j.in
	if w == nil {
		const maxPending = 1 << 20
		if len(p) > maxPending-len(j.buf) {
			j.mu.Unlock()
			return errors.New("stdin buffer exceeded 1 MiB before process startup")
		}
		j.buf = append(j.buf, p...)
		j.mu.Unlock()
		return nil
	}
	j.mu.Unlock()
	return writeAll(w, p)
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (j *jobIO) setSize(rows, cols uint16) {
	j.mu.Lock()
	j.rows, j.cols = rows, cols
	fn := j.resize
	j.mu.Unlock()
	if fn != nil {
		fn(rows, cols)
	}
}

func (j *jobIO) closeInput() error {
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	j.mu.Lock()
	if j.eof || j.closed {
		j.mu.Unlock()
		return nil
	}
	j.eof = true
	w := j.in
	isPTY := j.pty
	if isPTY {
		if w == nil {
			j.buf = append(j.buf, 4)
		}
	} else {
		j.in = nil
	}
	j.mu.Unlock()
	if w != nil && isPTY {
		return writeAll(w, []byte{4})
	} else if w != nil {
		return w.Close()
	}
	return nil
}

func Open(base string, l Limits, r Runner) (*Server, error) {
	if l.Slots < 1 || l.Memory < 1 || l.CPUs < 1 {
		return nil, errors.New("invalid server limits")
	}
	for _, d := range []string{"work", "cache", "jobs"} {
		if e := os.MkdirAll(filepath.Join(base, d), 0700); e != nil {
			return nil, e
		}
	}
	db, e := sql.Open("sqlite", base+"/state.db")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if _, e = db.Exec("CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY, workspace TEXT, state TEXT, created INTEGER, code INTEGER, error TEXT)"); e != nil {
		return nil, e
	}
	s := &Server{base: base, db: db, limits: l, runner: r, busy: map[string]bool{}, active: map[string]context.CancelFunc{}, wakers: map[string]chan struct{}{}, slots: make(chan struct{}, l.Slots)}
	s.providers = make(map[string]toolchain.Provider)
	if runner, ok := r.(interface {
		Toolchains() map[string]toolchain.Provider
	}); ok {
		s.providers = runner.Toolchains()
	}
	jobs, e := s.list("WHERE code<0")
	if e != nil {
		return nil, e
	}
	for _, j := range jobs {
		if e = r.Cleanup(j.ID); e != nil {
			return nil, e
		}
		s.update(j.ID, "failed", 125, "server restarted, submit again")
	}
	return s, nil
}
func (s *Server) waker(id string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.wakers[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.wakers[id] = ch
	}
	return ch
}
func (s *Server) wake(id string) {
	s.mu.Lock()
	ch := s.wakers[id]
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
func (s *Server) update(id, state string, code int, msg string) error {
	_, e := s.db.Exec("UPDATE jobs SET state=?, code=?, error=? WHERE id=?", state, code, msg, id)
	s.wake(id)
	return e
}
func (s *Server) list(filter string, args ...any) ([]model.Job, error) {
	rows, e := s.db.Query("SELECT * FROM jobs "+filter+" ORDER BY created DESC LIMIT 200", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	res := []model.Job{}
	for rows.Next() {
		var j model.Job
		var t int64
		if e = rows.Scan(&j.ID, &j.Workspace, &j.State, &t, &j.Exit, &j.Error); e != nil {
			return nil, e
		}
		j.Created = time.Unix(t, 0)
		res = append(res, j)
	}
	return res, rows.Err()
}
func (s *Server) job(id string) (model.Job, error) {
	js, e := s.list("WHERE id=?", id)
	if e != nil {
		return model.Job{}, e
	}
	if len(js) != 1 {
		return model.Job{}, errors.New("unknown job")
	}
	return js[0], nil
}
func (s *Server) Serve(conn net.Conn) {
	defer conn.Close()
	c := wire.New(conn, conn)
	if e := s.handle(c); e != nil {
		_ = c.Send(model.Event{Kind: "error", Text: e.Error(), Code: 125})
	}
}
func remoteShell() string {
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if !filepath.IsAbs(shell) || strings.ContainsAny(shell, " \t\r\n\x00\"'`$;|&<>") {
		return "/bin/sh"
	}
	return shell
}
func (s *Server) handle(c *wire.Conn) error {
	if e := c.Send(model.Event{Kind: "hello", Code: model.Protocol, Data: model.JSON(map[string]any{"toolchains": s.providerIDs(), "gccChoice": s.providers["gcc"] != nil, "gccAcquisition": s.providers["gcc"] != nil, "gccNegotiation": s.providers["gcc"] != nil, "delta": true, "pty": true, "stdin": true, "version": model.Version, "arch": runtime.GOARCH, "shell": remoteShell(), "limits": s.limits})}); e != nil {
		return e
	}
	var req model.Request
	if e := c.Read(&req); e != nil {
		return e
	}
	if req.ID != "" && !model.Name.MatchString(req.ID) {
		return errors.New("invalid id")
	}
	var data any
	var e error
	switch req.Op {
	case "doctor":
		data = "ready"
	case "negotiate-gcc", "negotiate-toolchain":
		return s.negotiateToolchains(c, req)
	case "run":
		if req.Compiler != nil || len(req.Toolchains) > 0 {
			return errors.New("missing compiler negotiation")
		}
		return s.submit(c, req)
	case "jobs":
		data, e = s.list("")
	case "logs":
		return s.follow(c, req.ID)
	case "fetch", "fetch-delta":
		return s.fetch(c, req.ID, req.Op == "fetch-delta")
	case "cancel":
		s.mu.Lock()
		cancel := s.active[req.ID]
		if cancel != nil {
			cancel()
		}
		s.mu.Unlock()
		if cancel == nil {
			return errors.New("job is not active")
		}
		data = "cancellation requested"
	case "workspace list", "workspace remove", "cache list", "cache prune":
		data, e = s.storage(req.Op, req.ID)
	default:
		return errors.New("unknown operation")
	}
	if e != nil {
		return e
	}
	return c.Send(model.Event{Kind: "done", Data: model.JSON(data)})
}
func (s *Server) submit(c *wire.Conn, q model.Request) error {
	if !model.Name.MatchString(q.Workspace) {
		return errors.New("invalid workspace")
	}
	if e := q.Plan.Validate(); e != nil {
		return e
	}
	timeout, e := s.limits.resolve(&q.Plan)
	if e != nil {
		return e
	}
	s.mu.Lock()
	if s.busy[q.Workspace] {
		s.mu.Unlock()
		return errors.New("workspace is busy")
	}
	s.busy[q.Workspace] = true
	s.mu.Unlock()
	key := make([]byte, 12)
	rand.Read(key)
	id := hex.EncodeToString(key)
	accepted := false
	defer func() {
		if !accepted {
			s.release(id, q.Workspace)
			s.update(id, "failed", 125, "incomplete synchronization")
		}
	}()
	if _, e = s.db.Exec("INSERT INTO jobs VALUES(?,?,?,?,?,?)", id, q.Workspace, "syncing", time.Now().Unix(), -1, ""); e != nil {
		return e
	}
	dir := s.base + "/work/" + q.Workspace
	for _, d := range []string{dir + "/src", dir + "/blobs", s.base + "/jobs/" + id} {
		if e = os.MkdirAll(d, 0700); e != nil {
			return e
		}
	}
	var missing []model.File
	seen := map[string]bool{}
	var bytes int64
	for _, f := range q.Files {
		if !f.Valid() || workspace.Sensitive(f.Path) {
			return fmt.Errorf("invalid file: %q", f.Path)
		}
		if f.Size > int64(s.limits.Budget)<<30-bytes {
			return errors.New("workspace exceeds size budget")
		}
		bytes += f.Size
		if seen[f.Hash] || f.Link != "" {
			continue
		}
		seen[f.Hash] = true
		if i, e := os.Stat(dir + "/blobs/" + f.Hash); e != nil || i.Size() != f.Size {
			missing = append(missing, f)
		}
	}
	if e = c.Send(model.Event{Kind: "need", ID: id, Files: missing}); e != nil {
		return e
	}
	blobs, e := os.OpenRoot(dir + "/blobs")
	if e != nil {
		return e
	}
	defer blobs.Close()
	for _, f := range missing {
		_ = blobs.Remove(f.Hash + ".part")
	}
	if e = c.Receive(blobs, missing, true); e != nil {
		return e
	}
	if e = workspace.Apply(dir, q.Files); e != nil {
		return e
	}
	if entries, err := os.ReadDir(dir + "/blobs"); err == nil {
		for _, f := range entries {
			if !seen[f.Name()] {
				_ = blobs.Remove(f.Name())
			}
		}
	}
	now := time.Now()
	os.Chtimes(dir, now, now)
	if e = s.update(id, "queued", -1, ""); e != nil {
		return e
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.active[id] = cancel
	s.mu.Unlock()
	accepted = true
	for _, key := range q.Plan.ToolchainCaches {
		if err := touchCompiler(s.compilerDir(key)); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	ioState := &jobIO{pty: q.PTY, rows: q.Rows, cols: q.Cols}
	go s.run(ctx, cancel, id, q, timeout, ioState)
	if e = c.Send(model.Event{Kind: "accepted", ID: id}); e != nil {
		cancel()
		ioState.Close()
		return e
	}
	if q.Stdin || q.PTY {
		go s.readInput(c, ioState, cancel)
	}
	return s.follow(c, id)
}
func (s *Server) readInput(c *wire.Conn, ioState *jobIO, cancel context.CancelFunc) {
	for {
		var ev model.Event
		if e := c.Read(&ev); e != nil {
			if ioState.closeInput() != nil {
				cancel()
			}
			return
		}
		switch ev.Kind {
		case "stdin":
			data := ev.Bytes
			if len(data) == 0 && ev.Text != "" {
				data = []byte(ev.Text)
			}
			if len(data) > 0 {
				if ioState.write(data) != nil {
					cancel()
					return
				}
			}
		case "resize":
			if ev.Rows > 0 && ev.Cols > 0 {
				ioState.setSize(ev.Rows, ev.Cols)
			}
		case "eof":
			if ioState.closeInput() != nil {
				cancel()
				return
			}
		}
	}
}
func (s *Server) release(id, ws string) {
	s.mu.Lock()
	delete(s.active, id)
	delete(s.busy, ws)
	s.mu.Unlock()
}

type logStream struct {
	kind string
	mu   *sync.Mutex
	f    *os.File
	wake func()
	size *int64
}

const maxJobLogBytes int64 = 1 << 30

func (w logStream) Write(p []byte) (int, error) {
	w.mu.Lock()
	if int64(len(p)) > maxJobLogBytes-*w.size {
		w.mu.Unlock()
		return 0, errors.New("job output exceeded 1 GiB limit")
	}
	ev := model.Event{Kind: w.kind}
	if utf8.Valid(p) {
		ev.Text = string(p)
	} else {
		ev.Bytes = p
	}
	e := wire.Write(w.f, ev)
	if e == nil {
		*w.size += int64(len(p))
	}
	w.mu.Unlock()
	if e != nil {
		return 0, e
	}
	if w.wake != nil {
		w.wake()
	}
	return len(p), nil
}
func (s *Server) run(ctx context.Context, cancel context.CancelFunc, id string, q model.Request, timeout time.Duration, ioState *jobIO) {
	defer cancel()
	state, code, msg := "failed", 125, ""
	defer func() {
		ioState.Close()
		s.release(id, q.Workspace)
		if e := s.update(id, state, code, msg); e != nil {
			fmt.Fprintln(os.Stderr, e)
		}
		s.mu.Lock()
		delete(s.wakers, id)
		s.mu.Unlock()
	}()
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		state = "cancelled"
		code = 130
		return
	}
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	dir := s.base + "/jobs/" + id
	f, e := os.Create(dir + "/log")
	if e != nil {
		msg = e.Error()
		return
	}
	defer f.Close()
	mu := &sync.Mutex{}
	var logBytes int64
	src := s.base + "/work/" + q.Workspace + "/src"
	s.update(id, "running", -1, "")
	wake := func() { s.wake(id) }
	code, e = s.runner.Run(ctx, id, src, q.Plan, RunIO{
		Out:    logStream{"stdout", mu, f, wake, &logBytes},
		Err:    logStream{"stderr", mu, f, wake, &logBytes},
		PTY:    q.PTY,
		Stdin:  q.Stdin || q.PTY,
		Term:   q.Term,
		Rows:   q.Rows,
		Cols:   q.Cols,
		Attach: ioState.Attach,
		Detach: ioState.Detach,
		Size:   ioState.Size,
	})
	if ctx.Err() != nil {
		state = "cancelled"
		msg = ctx.Err().Error()
		code = 130
		if ctx.Err() == context.DeadlineExceeded {
			state = "failed"
			code = 124
		}
		return
	}
	if e != nil {
		msg = e.Error()
		if code < 1 {
			code = 125
		}
		return
	}
	s.update(id, "collecting", -1, "")
	files, e := workspace.Collect(src, dir+"/out", q.Plan.Artifacts)
	if e == nil {
		e = workspace.Atomic(dir+"/files", model.JSON(files))
	}
	if e != nil {
		msg = e.Error()
		code = 125
		return
	}
	if code == 0 {
		state = "succeeded"
	}
}
func (s *Server) follow(c *wire.Conn, id string) error {
	var f *os.File
	var r *wire.Conn
	prev := ""
	wake := s.waker(id)
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	for {
		j, e := s.job(id)
		if e != nil {
			return e
		}
		if j.State != prev {
			if e = c.Send(model.Event{Kind: "state", ID: id, Text: j.State}); e != nil {
				return e
			}
			prev = j.State
		}
		if f == nil {
			f, e = os.Open(s.base + "/jobs/" + id + "/log")
			if e == nil {
				r = wire.New(f, io.Discard)
			}
		}
		if f != nil {
			for {
				pos, _ := f.Seek(0, io.SeekCurrent)
				pos -= int64(r.R.Buffered())
				var ev model.Event
				e = r.Read(&ev)
				if errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF) {
					f.Seek(pos, io.SeekStart)
					r.R.Reset(f)
					break
				}
				if e != nil {
					return e
				}
				if e = c.Send(ev); e != nil {
					return e
				}
			}
		}
		if j.Exit >= 0 {
			return c.Send(model.Event{Kind: "done", ID: id, Code: j.Exit, Text: j.Error})
		}
		select {
		case <-wake:
		case <-time.After(125 * time.Millisecond):
		}
	}
}
func (s *Server) fetch(c *wire.Conn, id string, delta bool) error {
	j, e := s.job(id)
	if e != nil {
		return e
	}
	if j.Exit < 0 {
		return errors.New("job still running")
	}
	dir := s.base + "/jobs/" + id
	b, e := os.ReadFile(dir + "/files")
	if e != nil {
		return errors.New("artifacts unavailable")
	}
	var files []model.File
	if e = json.Unmarshal(b, &files); e != nil {
		return e
	}
	if e = c.Send(model.Event{Kind: "artifacts", Files: files}); e != nil {
		return e
	}
	if len(files) == 0 {
		return nil
	}
	root, e := os.OpenRoot(dir + "/out")
	if e != nil {
		return e
	}
	defer root.Close()
	if delta {
		var want []string
		if e = c.Read(&want); e != nil {
			return e
		}
		selected := map[string]bool{}
		for _, p := range want {
			selected[p] = true
		}
		var chosen []model.File
		for _, f := range files {
			if selected[f.Path] {
				chosen = append(chosen, f)
			}
		}
		files = chosen
	}
	return c.Upload(root, files)
}
func (s *Server) storage(op, id string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.base + "/work"
	if strings.HasPrefix(op, "cache") {
		dir = s.base + "/cache"
	}
	ents, e := os.ReadDir(dir)
	if e != nil {
		return nil, e
	}
	var names []string
	if op == "workspace remove" && (!model.Name.MatchString(id) || s.busy[id]) {
		return nil, errors.New("invalid or active workspace")
	}
	if op == "cache prune" && (len(s.busy) != 0 || s.negotiating != 0) {
		return nil, errors.New("jobs active")
	}
	for _, f := range ents {
		if op == "workspace remove" && f.Name() != id {
			continue
		}
		if op == "workspace remove" || op == "cache prune" {
			if e = os.RemoveAll(dir + "/" + f.Name()); e != nil {
				return nil, e
			}
		}
		names = append(names, f.Name())
	}
	return names, nil
}
