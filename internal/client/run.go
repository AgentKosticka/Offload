package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v3"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/workspace"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

func (o *options) project(root *os.Root) error {
	i, e := root.Lstat("offload.yaml")
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil || !i.Mode().IsRegular() || i.Size() > 1<<20 {
		return errors.New("invalid project configuration")
	}
	b, e := root.ReadFile("offload.yaml")
	if e != nil {
		return e
	}
	var cfg struct {
		Image, Extension string
		Inputs           map[string]string
		Exclude          []string
	}
	if e = yaml.Unmarshal(b, &cfg); e != nil {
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
		cwd, e := os.Getwd()
		if e != nil {
			return 125, e
		}
		cwd, e = filepath.EvalSymlinks(cwd)
		if e != nil {
			return 125, e
		}
		if home, _ := os.UserHomeDir(); cwd == home || cwd == "/" {
			return 125, errors.New("select a dedicated working directory")
		}
		root, e = os.OpenRoot(cwd)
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
		req.Workspace = model.Key(cwd, p.Extension, p.Environment.Image)
		o.ui.Start("Scanning workspace", 0)
		req.Files, e = workspace.Scan(root, append(exclude, o.excludes...), o.dir+"/inventory/"+req.Workspace)
		o.ui.Stop()
		if e != nil {
			return 125, e
		}
		if preview {
			return 0, o.ui.Plan(req)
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
			done := make(chan struct{})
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
		case "stdout", "stderr":
			if o.ui.JSON {
				o.ui.Event(ev)
				continue
			}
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
			if ev.Text != "" {
				o.ui.Stream(strings.HasSuffix(ev.Text, "\n"))
			}
			fmt.Fprint(w, ev.Text)
		case "done":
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
