package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/charmbracelet/x/term"
	"go.yaml.in/yaml/v3"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/workspace"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

func openProject() (*os.Root, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, err
	}
	if home, _ := os.UserHomeDir(); cwd == home || cwd == "/" {
		return nil, errors.New("select a dedicated working directory")
	}
	return os.OpenRoot(cwd)
}

type projectConfig struct {
	Image, Extension string
	Inputs           map[string]string
	Exclude          []string
}

// Keep reading project metadata separate from approving and applying it.
func readProject(root *os.Root) (projectConfig, []byte, error) {
	var cfg projectConfig
	i, e := root.Lstat("offload.yaml")
	if os.IsNotExist(e) {
		return cfg, nil, nil
	}
	if e != nil || !i.Mode().IsRegular() || i.Size() > 1<<20 {
		return cfg, nil, errors.New("invalid project configuration")
	}
	b, e := root.ReadFile("offload.yaml")
	if e != nil {
		return cfg, nil, e
	}
	e = yaml.Unmarshal(b, &cfg)
	return cfg, b, e
}

func (o *options) project(root *os.Root) error {
	cfg, b, e := readProject(root)
	if e != nil || b == nil {
		return e
	}
	if o.Trust[root.Name()] != model.Hash(b) {
		if !o.approve("Trust project configuration " + root.Name() + "?\n" + string(b)) {
			return errors.New("project not trusted")
		}
		o.Trust[root.Name()] = model.Hash(b)
		if e = o.save(); e != nil {
			return e
		}
	}
	if o.image == "" {
		o.image = cfg.Image
	}
	if o.extension == "" {
		o.extension = cfg.Extension
	}
	o.excludes = cfg.Exclude
	for k, v := range cfg.Inputs {
		if _, set := o.inputs[k]; !set {
			o.inputs[k] = v
		}
	}
	return nil
}
func (o *options) execute(a, raw []string) (int, error) {
	req := model.Request{Op: "run"}
	preview := len(a) > 0 && a[0] == "plan"
	if preview {
		a = a[1:]
	}
	if len(a) > 0 && !preview {
		switch a[0] {
		case "jobs", "doctor", "logs", "cancel", "fetch", "cache", "workspace":
			req.Op = a[0]
			a = a[1:]
			if req.Op == "cache" || req.Op == "workspace" {
				if len(a) == 0 {
					return 2, errors.New("missing operation")
				}
				req.Op += " " + a[0]
				a = a[1:]
			}
			if len(a) > 0 {
				req.ID = a[0]
			}
			if req.Op == "fetch" {
				return 0, o.fetch(req.ID)
			}
		}
	}
	var s *session
	var e error
	var caps json.RawMessage
	if !preview {
		o.ui.Start("Connecting to "+o.server, 0)
		s, e = o.connectContext(context.Background(), os.Stderr, req.Op == "run" && !o.detach)
		o.ui.Stop()
		if e != nil {
			return 125, e
		}
		defer s.close()
		caps = s.hello.Data
		if req.Op == "logs" {
			o.ui.Header("Logs · " + req.ID)
		}
		if req.Op == "doctor" {
			return 0, o.ui.Doctor(o.server, caps)
		}
	}
	var plugin extensions.Package
	var root *os.Root
	var start = time.Now()
	if req.Op == "run" {
		root, e = openProject()
		if e != nil {
			return 125, e
		}
		defer root.Close()
		if e = o.project(root); e != nil {
			return 125, e
		}
		var p model.Plan
		var exclude []string
		if len(raw) > 0 && len(a) == 0 {
			if o.image == "" {
				o.image = o.Image
			}
			if o.image == "" {
				return 2, errors.New("select an image using --image")
			}
			p = model.Plan{API: model.API, Environment: model.Environment{Image: o.image}, Steps: []model.Step{{Argv: raw}}, Network: "none"}
		} else if len(a) == 1 && len(raw) == 0 {
			ext, e := o.store().Select(root, o.extension, a[0])
			if e != nil {
				return 2, e
			}
			plugin = ext
			p, exclude, e = ext.Plan(root, a[0], o.inputs, caps)
			if e != nil {
				return 2, e
			}
		} else {
			return 2, errors.New("provide a single action or -- COMMAND")
		}
		if p.Extension != "" {
			if x := o.Bindings[o.server+"/"+p.Extension]; x != "" {
				p.Environment.Image = x
			}
			if o.image != "" {
				p.Environment.Image = o.image
			}
		}
		if o.network {
			p.Network = "bridge"
		}
		if o.cpus > 0 {
			p.Resources.CPUs = o.cpus
		}
		if o.memory != "" {
			p.Resources.Memory = o.memory
		}
		if o.timeout != "" {
			p.Resources.Timeout = o.timeout
		}
		for _, x := range o.outputs {
			from, to, ok := strings.Cut(x, "=")
			if !ok {
				to = from
			}
			p.Artifacts = append(p.Artifacts, model.Artifact{From: from, To: to})
		}
		if e = p.Validate(); e != nil {
			return 2, e
		}
		req.Plan = p
		req.Workspace = model.Key(root.Name(), p.Extension, p.Environment.Image)
		o.ui.Start("Scanning workspace", 0)
		req.Files, e = workspace.Scan(root, append(exclude, o.excludes...), o.dir+"/inventory/"+req.Workspace)
		o.ui.Stop()
		if e != nil {
			return 125, e
		}
		if preview {
			return 0, o.ui.Plan(req)
		}
		var serverCaps struct {
			PTY, Stdin bool
		}
		_ = json.Unmarshal(caps, &serverCaps)
		if !o.detach {
			isTTY := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) && os.Getenv("TERM") != "dumb"
			ci := strings.ToLower(os.Getenv("CI"))
			inCI := ci != "" && ci != "false" && ci != "0"
			if o.pty {
				if !serverCaps.PTY {
					return 125, errors.New("server does not support PTY")
				}
				req.PTY = true
			} else if isTTY && !inCI && !o.ui.NonInteractive && !o.ui.JSON && o.ui.Mode != "plain" && serverCaps.PTY {
				req.PTY = true
			}
			if req.PTY {
				req.Term = os.Getenv("TERM")
				if req.Term == "" {
					req.Term = "xterm-256color"
				}
				req.Rows, req.Cols = terminalSize()
				req.Stdin = true
			} else if serverCaps.Stdin && (o.ui.JSON || !isCharDevice(os.Stdin) || !o.ui.NonInteractive) {
				req.Stdin = true
			}
		}
		action := "Run"
		if len(a) > 0 {
			action = a[0]
		}
		o.ui.Run(o.server, action, req)
		o.ui.Start("Synchronizing workspace", 0)
	}
	if e = s.Send(req); e != nil {
		return 125, e
	}
	var id string
	var syncCount int
	var bytes int64
	var rawMu sync.Mutex
	var rawState *term.State
	restoreTTY := func() {
		rawMu.Lock()
		st := rawState
		rawState = nil
		rawMu.Unlock()
		if st != nil {
			_ = term.Restore(os.Stdin.Fd(), st)
		}
	}
	defer restoreTTY()
	var inputStarted bool
	var done chan struct{}
	startPTYInput := func() {
		if inputStarted || !req.PTY || o.ui.JSON || done == nil {
			return
		}
		inputStarted = true
		o.ui.Stream(true)
		if term.IsTerminal(os.Stdin.Fd()) {
			if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
				rawMu.Lock()
				rawState = st
				rawMu.Unlock()
			}
		}
		go o.streamRawInput(s, done, false)
	}
	for {
		var ev model.Event
		if e = s.Read(&ev); e != nil {
			return 125, fmt.Errorf("connection lost for job %s, check offload jobs: %w", id, e)
		}
		switch ev.Kind {
		case "error":
			return 125, errors.New(ev.Text)
		case "need":
			id = ev.ID
			allowed := map[string]model.File{}
			for _, f := range req.Files {
				allowed[f.Path] = f
			}
			for _, f := range ev.Files {
				if allowed[f.Path] != f {
					return 125, errors.New("server requested unexpected file")
				}
				bytes += f.Size
			}
			syncCount = len(ev.Files)
			s.Progress = o.ui.Start("Uploading workspace", bytes)
			if e = s.Upload(root, ev.Files); e != nil {
				return 125, e
			}
			o.ui.Start("Applying workspace", 0)
		case "accepted":
			if o.detach {
				o.ui.Accepted(ev, syncCount, bytes, time.Since(start))
				o.ui.Notice("Follow with offload logs " + id)
				if o.ui.Quiet && !o.ui.JSON {
					fmt.Println(id)
				}
				return 0, nil
			}
			ch := make(chan os.Signal, 1)
			signal.Notify(ch, os.Interrupt)
			defer signal.Stop(ch)
			done = make(chan struct{})
			defer close(done)
			go func(jobID string) {
				select {
				case <-ch:
					cs, err := o.connect()
					if err == nil {
						defer cs.close()
						cs.Send(model.Request{Op: "cancel", ID: jobID})
						cs.Read(&model.Event{})
					}
				case <-done:
				}
			}(id)
			o.ui.Accepted(ev, syncCount, bytes, time.Since(start))
			if req.Stdin {
				if o.ui.JSON {
					go o.streamJSONInput(s, done)
				} else if req.PTY {
					go streamResize(s, done)
				} else {
					go o.streamRawInput(s, done, true)
				}
			}
		case "state":
			if ev.Text == "running" && req.PTY && !o.ui.JSON {
				startPTYInput()
			}
			o.ui.Event(ev)
		case "stdout", "stderr":
			if o.ui.JSON {
				o.ui.Event(ev)
				continue
			}
			startPTYInput()
			w := os.Stdout
			if ev.Kind == "stderr" {
				w = os.Stderr
			}
			if len(ev.Bytes) > 0 {
				o.ui.Stream(ev.Bytes[len(ev.Bytes)-1] == '\n')
				w.Write(ev.Bytes)
				continue
			}
			if root != nil && req.Plan.Extension != "" {
				ev.Text = plugin.Diagnostic(ev.Text)
				ev.Text = strings.ReplaceAll(ev.Text, "/workspace/", root.Name()+"/")
			}
			if ev.Kind == "stderr" && rawState != nil && ev.Text != "" {
				ev.Text = normalizeCRLF(ev.Text)
			}
			if ev.Text != "" {
				o.ui.Stream(strings.HasSuffix(ev.Text, "\n"))
			}
			fmt.Fprint(w, ev.Text)
		case "done":
			restoreTTY()
			if len(ev.Data) > 0 {
				if req.Op == "jobs" {
					return ev.Code, o.ui.Jobs(ev.Data)
				}
				return ev.Code, o.ui.Display(req.Op, ev.Data)
			}
			o.ui.Finish(ev, time.Since(start), req.Op == "logs")
			if req.Op == "run" && ev.Code == 0 && !o.noFetch && len(req.Plan.Artifacts) > 0 {
				if e = o.fetch(id); e != nil {
					return 125, e
				}
			}
			return ev.Code, nil
		default:
			o.ui.Event(ev)
		}
	}
}

func terminalSize() (uint16, uint16) {
	if w, h, err := term.GetSize(os.Stdout.Fd()); err == nil && w > 0 && h > 0 {
		return uint16(h), uint16(w)
	}
	cols, _ := strconv.Atoi(os.Getenv("COLUMNS"))
	rows, _ := strconv.Atoi(os.Getenv("LINES"))
	if rows <= 0 {
		rows = 24
	}
	if cols <= 0 {
		cols = 80
	}
	return uint16(rows), uint16(cols)
}

func isCharDevice(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func normalizeCRLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func streamResize(s *session, done <-chan struct{}) {
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	for {
		select {
		case <-winch:
			r, c := terminalSize()
			if s.Send(model.Event{Kind: "resize", Rows: r, Cols: c}) != nil {
				return
			}
		case <-done:
			return
		}
	}
}

func (o *options) streamRawInput(s *session, done <-chan struct{}, sendEOF bool) {
	r := o.stdinReader()
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			select {
			case <-done:
				return
			default:
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			ev := model.Event{Kind: "stdin"}
			if utf8.Valid(chunk) {
				ev.Text = string(chunk)
			} else {
				ev.Bytes = chunk
			}
			if s.Send(ev) != nil {
				return
			}
		}
		if err != nil {
			if sendEOF {
				_ = s.Send(model.Event{Kind: "eof"})
			}
			return
		}
	}
}

func (o *options) streamJSONInput(s *session, done <-chan struct{}) {
	r := o.stdinReader()
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			select {
			case <-done:
				return
			default:
			}
			var ev model.Event
			if json.Unmarshal(line, &ev) == nil {
				switch ev.Kind {
				case "stdin", "resize", "eof":
					if s.Send(ev) != nil {
						return
					}
					if ev.Kind == "eof" {
						return
					}
				}
			}
		}
		if err != nil {
			_ = s.Send(model.Event{Kind: "eof"})
			return
		}
	}
}
func (o *options) fetch(id string) error {
	o.ui.Start("Checking artifacts", 0)
	s, e := o.connect()
	if e != nil {
		return e
	}
	defer s.close()
	var caps struct{ Delta bool }
	_ = json.Unmarshal(s.hello.Data, &caps)
	op := "fetch"
	if caps.Delta {
		op = "fetch-delta"
	}
	if e = s.Send(model.Request{Op: op, ID: id}); e != nil {
		return e
	}
	var ev model.Event
	if e = s.Read(&ev); e != nil {
		return e
	}
	o.ui.Stop()
	if ev.Kind != "artifacts" {
		return errors.New(ev.Text)
	}
	if len(ev.Files) == 0 {
		o.ui.Event(model.Event{Kind: "artifacts", Text: "no matching files"})
		return nil
	}
	dir, e := filepath.Abs(o.outputDir)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	dir, e = filepath.EvalSymlinks(dir)
	if e != nil {
		return e
	}
	dst, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer dst.Close()
	tmp, e := os.MkdirTemp(dir, ".offload-download-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	stage, e := os.OpenRoot(tmp)
	if e != nil {
		return e
	}
	defer stage.Close()
	var bytes int64
	var needed []model.File
	var paths []string
	record := o.dir + "/downloads/" + model.Key(dir)
	hashes := map[string]string{}
	if b, err := os.ReadFile(record); err == nil {
		_ = json.Unmarshal(b, &hashes)
	}
	for _, f := range ev.Files {
		if !f.Valid() || workspace.Sensitive(f.Path) {
			return errors.New("unsafe artifact")
		}
		for d := filepath.Dir(f.Path); d != "."; d = filepath.Dir(d) {
			if st, err := dst.Lstat(d); err == nil && !st.IsDir() {
				return errors.New("artifact destination contains symlink or file")
			}
		}
		if i, err := dst.Lstat(f.Path); err == nil {
			if !i.Mode().IsRegular() {
				return fmt.Errorf("invalid output %s", f.Path)
			}
			if !o.overwrite {
				h, err := workspace.Digest(dst, f.Path)
				if caps.Delta && err == nil && h == f.Hash && i.Mode().Perm() == f.Mode {
					continue
				}
				if err != nil || h != f.Hash && h != hashes[f.Path] {
					return fmt.Errorf("refusing to overwrite %q, use --output-dir or --overwrite", f.Path)
				}
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		bytes += f.Size
		needed = append(needed, f)
		paths = append(paths, f.Path)
	}
	if caps.Delta {
		if e = s.Send(paths); e != nil {
			return e
		}
	}
	ev.Files = needed
	s.Progress = o.ui.Start("Downloading artifacts", bytes)
	if e = s.Receive(stage, ev.Files, false); e != nil {
		return e
	}
	for _, f := range ev.Files {
		if e = dst.MkdirAll(filepath.Dir(f.Path), 0755); e != nil {
			return e
		}
		if e = stage.Chmod(f.Path, f.Mode&0777); e != nil {
			return e
		}
		if e = dst.Rename(filepath.Base(tmp)+"/"+f.Path, f.Path); e != nil {
			return e
		}
		hashes[f.Path] = f.Hash
	}
	if e = workspace.Atomic(record, model.JSON(hashes)); e != nil {
		return e
	}
	o.ui.Downloaded(id, ev.Files, bytes)
	return nil
}
