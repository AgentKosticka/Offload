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
	"offload.dev/offload/internal/ui"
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
	RequireHostVersion bool `yaml:"requireHostVersion"`
	Image, Extension   string
	Inputs             map[string]string
	Exclude            []string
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
		if !o.approve("Trust project configuration " + root.Name() + "?\nApproval lasts until this file changes. Revoke with offload permissions revoke offload.yaml or Offload: Manage Permissions in VS Code.\n\n" + string(b)) {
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
	o.requireHostVersion = o.requireHostVersion || cfg.RequireHostVersion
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
				return 0, o.fetch(req.ID, nil)
			}
		}
	}
	var s *session
	var e error
	var caps json.RawMessage
	connect := func() error {
		if req.Op == "run" {
			o.ui.Phase("Connecting to "+o.server, 0)
		} else {
			o.ui.Start("Connecting to "+o.server, 0)
		}
		defer o.ui.Stop()
		s, e = o.connectContext(context.Background(), os.Stderr, req.Op == "run" && !o.detach)
		if e == nil {
			caps = s.hello.Data
		}
		return e
	}
	defer func() {
		if s != nil {
			s.close()
		}
	}()
	if !preview && (req.Op != "run" || len(raw) > 0) {
		if e = connect(); e != nil {
			return 125, e
		}
		if req.Op == "logs" {
			o.ui.Header("Logs · " + req.ID)
		}
		if req.Op == "doctor" {
			return 0, o.ui.Doctor(o.server, caps)
		}
	}
	var plugin extensions.Package
	var statePath, key string
	var previous receipt
	var cleanPaths []string
	var lifecycle extensions.Action
	var tools []*toolChoice
	var requirements extensions.Requirements
	managed := !preview && !o.detach && !o.noFetch && o.outputDir == "." && len(o.outputs) == 0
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
			lifecycle = ext.Actions[a[0]]
			if managed {
				pathFor := func(action string) string {
					return o.dir + "/receipts/" + model.Key(root.Name(), ext.Metadata.ID, action)
				}
				for _, target := range lifecycle.Clean {
					cleanPaths = append(cleanPaths, pathFor(target))
				}
				if len(lifecycle.Fresh) > 0 {
					statePath = pathFor(a[0])
					previous = readReceipt(statePath)
					if previous.Key != "" && !o.overwrite && !o.reselectCompiler {
						caps = previous.Caps
					}
				}
			}
		} else {
			return 2, errors.New("provide a single action or -- COMMAND")
		}
		// Replay planning with the last successful handshake for a local check.
		// A miss must always replan with live worker capabilities.
		for {
			if plugin.Metadata.ID != "" {
				if !preview && s == nil && len(caps) == 0 {
					if e = connect(); e != nil {
						return 125, e
					}
				}
				p, exclude, requirements, e = plugin.Discover(root, a[0], o.inputs, caps)
				if e != nil {
					if !preview && s == nil {
						caps = nil
						continue
					}
					return 2, e
				}
			}
			selectedImage := p.Environment.Image
			o.applyOverrides(&p)
			if p.Environment.Image != selectedImage && (len(plugin.Requires) > 0 || len(requirements.Runtime) > 0 || len(p.Environment.Provides) > 0 || p.Environment.Arch != "") {
				return 2, errors.New("image override would bypass declared worker capabilities")
			}
			if e = p.Validate(); e != nil {
				return 2, e
			}
			req.Plan = p
			req.Workspace = model.Key(root.Name(), p.Extension, p.Environment.Image)
			if spec := plugin.Integration; spec != nil || len(lifecycle.Fresh) > 0 || len(lifecycle.Clean) > 0 {
				// Keep native build history private to this client, even when two
				// machines have checkouts with identical absolute paths.
				namespace, err := clientNamespace(o.dir)
				if err != nil {
					return 125, err
				}
				req.Workspace = model.Key(namespace, req.Workspace)
				if spec != nil && !preview && (statePath != "" || len(requirements.Toolchains) > 0) {
					if e = o.integrate(root, plugin); e != nil {
						return 125, e
					}
				}
				if !preview && (tools == nil || s != nil) {
					tools, e = o.inspectTools(root.Name(), requirements)
					if e != nil {
						return 125, e
					}
				}
				if spec != nil && spec.Cache != "" {
					exclude = append(exclude, "/"+spec.Cache+"/")
				}
			}
			if !preview {
				o.ui.Phase("Checking workspace for changes", 0)
			}
			req.Files, e = workspace.Scan(root, append(exclude, o.excludes...), o.dir+"/inventory/"+req.Workspace)
			o.ui.Stop()
			if e != nil {
				return 125, e
			}
			if preview {
				return 0, o.ui.Plan(req)
			}
			if e = o.resolveTools(s, &req, tools); e != nil {
				return 125, e
			}
			if statePath == "" {
				break
			}
			key = model.Hash(model.JSON([]any{
				o.server, o.Servers[o.server], a[0], req.Workspace, p, req.Files, o.inputs, requirements, req.Toolchains,
				model.Hash(plugin.Files["offload-extension.yaml"]),
				model.Hash(plugin.Files[plugin.Plugin]), model.Hash(plugin.Files["integration"]),
			}))
			if !o.overwrite && !o.reselectCompiler && previous.fresh(root, key, lifecycle.Fresh) {
				if o.ui.JSON {
					o.ui.Event(model.Event{Kind: "fresh", Text: "Codebase up to date (" + a[0] + " UP-TO-DATE)"})
				} else if !o.ui.Quiet {
					fmt.Println("Codebase up to date (" + a[0] + " UP-TO-DATE)")
				}
				return 0, nil
			}
			if s == nil {
				caps = nil
				continue
			}
			if spec := plugin.Integration; spec != nil && spec.Cache != "" {
				entries, err := seeds(root, spec.Cache, previous.Files)
				if err != nil {
					return 125, err
				}
				req.Files = append(req.Files, entries...)
			}
			previous.Key = ""
			if e = workspace.Atomic(statePath, model.JSON(previous)); e != nil {
				return 125, e
			}
			break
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
		o.ui.Phase("Synchronizing workspace", 0)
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
			s.Progress = o.ui.Phase("Uploading workspace · "+ui.ByteSize(bytes), bytes)
			if e = s.Upload(root, ev.Files); e != nil {
				return 125, e
			}
			o.ui.Phase("Applying workspace", 0)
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
				var files []model.File
				if e = o.fetch(id, &files); e != nil {
					return 125, e
				}
				if statePath != "" {
					next := receipt{Key: key, Files: files, Caps: caps}
					if !next.fresh(root, key, lifecycle.Fresh) {
						return 125, errors.New("missing or invalid required build outputs")
					}
					if e = previous.publish(root, statePath, next, o.dir); e != nil {
						return 125, e
					}
				}
			}
			if ev.Code == 0 {
				for _, path := range cleanPaths {
					if e = readReceipt(path).publish(root, path, receipt{}, o.dir); e != nil {
						return 125, e
					}
				}
			}
			return ev.Code, nil
		default:
			o.ui.Event(ev)
		}
	}
}

func (o *options) applyOverrides(p *model.Plan) {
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
func (o *options) fetch(id string, outputs *[]model.File) error {
	o.ui.Phase("Checking artifacts", 0)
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
		if json.Unmarshal(b, &hashes) != nil || hashes == nil {
			hashes = map[string]string{}
		}
	}
	// Recover a verified download interrupted between individual renames.
	var pending map[string]string
	if b, err := os.ReadFile(record + ".pending"); err == nil && json.Unmarshal(b, &pending) == nil {
		for path, hash := range pending {
			if st, err := dst.Lstat(path); err == nil && st.Mode().IsRegular() {
				if h, err := workspace.Digest(dst, path); err == nil && h == hash {
					hashes[path] = hash
				}
			}
		}
	}
	for _, f := range ev.Files {
		if !f.Valid() || f.Link != "" || workspace.Sensitive(f.Path) {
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
	if outputs != nil {
		*outputs = ev.Files
	}
	ev.Files = needed
	s.Progress = o.ui.Phase("Downloading artifacts · "+ui.ByteSize(bytes), bytes)
	if e = s.Receive(stage, ev.Files, false); e != nil {
		return e
	}
	pending = map[string]string{}
	for _, f := range ev.Files {
		pending[f.Path] = f.Hash
	}
	if e = workspace.Atomic(record, model.JSON(hashes)); e != nil {
		return e
	}
	if e = workspace.Atomic(record+".pending", model.JSON(pending)); e != nil {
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
	_ = os.Remove(record + ".pending")
	o.ui.Downloaded(id, ev.Files, bytes)
	return nil
}
