package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/creack/pty"
	"io"
	"maps"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var safeTerm = regexp.MustCompile("^[a-zA-Z0-9_.+-]{1,64}$")

type Docker struct{ Base string }

func (Docker) Toolchains() map[string]toolchain.Provider { return toolchain.Builtins() }

type drainingWriter struct {
	w   io.Writer
	err error
}

func (w *drainingWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return len(p), nil
	}
	n, err := w.w.Write(p)
	if err != nil {
		w.err = err
		return len(p), nil
	}
	if n != len(p) {
		w.err = io.ErrShortWrite
		return len(p), nil
	}
	return n, nil
}

func (l Limits) resolve(p *model.Plan) (time.Duration, error) {
	r := &p.Resources
	if r.CPUs == 0 {
		r.CPUs = l.CPUs
	}
	if r.Memory == "" {
		r.Memory = fmt.Sprintf("%dGiB", l.Memory)
	}
	if r.Timeout == "" {
		r.Timeout = "30m"
	}
	t, e := time.ParseDuration(r.Timeout)
	n, err := strconv.Atoi(strings.TrimSuffix(r.Memory, "GiB"))
	if e != nil || t <= 0 || t > 2*time.Hour || r.CPUs < 1 || r.CPUs > l.CPUs || err != nil || n < 1 || n > l.Memory || !strings.HasSuffix(r.Memory, "GiB") {
		return 0, fmt.Errorf("resource request exceeds policy: max %d CPUs, %dGiB, 2h", l.CPUs, l.Memory)
	}
	if p.Network == "" {
		p.Network = "none"
	}
	return t, nil
}
func (d Docker) Cleanup(id string) error {
	b, e := exec.Command("docker", "rm", "-f", "offload-"+id).CombinedOutput()
	if e != nil && !strings.Contains(string(b), "No such container") {
		return fmt.Errorf("cleanup: %s %w", b, e)
	}
	return nil
}
func (d Docker) Run(ctx context.Context, id, src string, p model.Plan, ioOpts RunIO) (int, error) {
	a := []string{"run", "--rm", "--name", "offload-" + id, "--user=0:0", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=512", "--network=" + p.Network, "--cpus=" + strconv.Itoa(p.Resources.CPUs), "--memory=" + strings.TrimSuffix(p.Resources.Memory, "GiB") + "g", "--mount", "type=bind,src=" + src + ",dst=/workspace"}
	var bins []string
	for _, id := range slices.Sorted(maps.Keys(p.ToolchainCaches)) {
		root := "/opt/offload-" + id
		src := filepath.Join(d.Base, "cache", p.ToolchainCaches[id], "sdk")
		a = append(a, "--mount", "type=bind,src="+src+",dst="+root+",readonly")
		bins = append(bins, root+"/bin")
	}
	for k, v := range p.Environment.Env {
		a = append(a, "--env", k+"="+v)
	}
	for _, c := range p.Caches {
		dir := d.Base + "/cache/" + model.Key(p.Extension, p.Environment.Image, runtime.GOARCH, c.ID, c.Key)
		if e := os.MkdirAll(dir, 0700); e != nil {
			return 125, e
		}
		now := time.Now()
		os.Chtimes(dir, now, now)
		a = append(a, "--mount", "type=bind,src="+dir+",dst="+c.Path)
	}
	for _, s := range p.Steps {
		if ctx.Err() != nil {
			return 130, ctx.Err()
		}
		args := append([]string{}, a...)
		if ioOpts.PTY {
			args = append(args, "-i", "-t")
			if _, hasTerm := p.Environment.Env["TERM"]; !hasTerm && safeTerm.MatchString(ioOpts.Term) {
				args = append(args, "--env", "TERM="+ioOpts.Term)
			}
		} else if ioOpts.Stdin && ioOpts.Attach != nil {
			args = append(args, "-i")
		}
		if len(bins) > 0 {
			s.Argv = append([]string{"/bin/sh", "-c", `export PATH="$1:$PATH"; shift; exec "$@"`, "offload-tools", strings.Join(bins, ":")}, s.Argv...)
		}
		args = append(args, "--workdir", filepath.Join("/workspace", s.Dir), "--entrypoint", s.Argv[0], p.Environment.Image)
		cmd := exec.CommandContext(ctx, "docker", append(args, s.Argv[1:]...)...)
		cmd.WaitDelay = 3 * time.Second
		var e error
		if ioOpts.PTY {
			rows, cols := ioOpts.Rows, ioOpts.Cols
			if ioOpts.Size != nil {
				if r, c := ioOpts.Size(); r > 0 && c > 0 {
					rows, cols = r, c
				}
			}
			if rows == 0 {
				rows = 24
			}
			if cols == 0 {
				cols = 80
			}
			var ptmx *os.File
			ptmx, e = pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
			if e != nil {
				return 125, e
			}
			doneOut := make(chan struct{})
			out := &drainingWriter{w: ioOpts.Out}
			go func() {
				defer close(doneOut)
				_, _ = io.Copy(out, ptmx)
			}()
			if ioOpts.Attach != nil {
				ioOpts.Attach(ptmx, func(r, c uint16) {
					_ = pty.Setsize(ptmx, &pty.Winsize{Rows: r, Cols: c})
				}, true)
			}
			e = cmd.Wait()
			if ioOpts.Detach != nil {
				ioOpts.Detach()
			}
			select {
			case <-doneOut:
			case <-time.After(2 * time.Second):
				_ = ptmx.Close()
				<-doneOut
			}
			_ = ptmx.Close()
			if e == nil && out.err != nil {
				e = out.err
			}
		} else if ioOpts.Stdin && ioOpts.Attach != nil {
			pr, pw, err := os.Pipe()
			if err != nil {
				return 125, err
			}
			cmd.Stdin = pr
			cmd.Stdout = ioOpts.Out
			cmd.Stderr = ioOpts.Err
			if e = cmd.Start(); e != nil {
				_ = pr.Close()
				_ = pw.Close()
				return 125, e
			}
			_ = pr.Close()
			ioOpts.Attach(pw, nil, false)
			e = cmd.Wait()
			if ioOpts.Detach != nil {
				ioOpts.Detach()
			}
			_ = pw.Close()
		} else {
			cmd.Stdout = ioOpts.Out
			cmd.Stderr = ioOpts.Err
			e = cmd.Run()
		}
		if ctx.Err() != nil {
			d.Cleanup(id)
			return 130, ctx.Err()
		}
		if e != nil {
			var exit *exec.ExitError
			if !errors.As(e, &exit) {
				return 125, e
			}
			if !s.AllowFailure || exit.ExitCode() == 125 {
				return exit.ExitCode(), nil
			}
		}
	}
	return 0, nil
}

// Maintenance runs only when idle, and touches only Offload-owned data.
func (s *Server) Maintain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.busy) > 0 || s.negotiating > 0 {
		return
	}
	type item struct {
		p     string
		mtime time.Time
		size  int64
	}
	var entries []item
	var total int64
	for _, kind := range []string{"work", "cache", "jobs"} {
		dir := filepath.Join(s.base, kind)
		dirs, _ := os.ReadDir(dir)
		for _, f := range dirs {
			if !f.IsDir() {
				continue
			}
			p := filepath.Join(dir, f.Name())
			i, e := f.Info()
			if e != nil {
				continue
			}
			var size int64
			filepath.Walk(p, func(_ string, in os.FileInfo, e error) error {
				if e == nil {
					size += in.Size()
				}
				return nil
			})
			days := s.limits.Days
			if kind == "jobs" {
				days = s.limits.Logs
			}
			if time.Since(i.ModTime()) > time.Duration(days)*24*time.Hour {
				os.RemoveAll(p)
				continue
			}
			entries = append(entries, item{p, i.ModTime(), size})
			total += size
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	for _, v := range entries {
		if total <= int64(s.limits.Budget)<<30 {
			break
		}
		if os.RemoveAll(v.p) == nil {
			total -= v.size
		}
	}
	s.db.Exec("DELETE FROM jobs WHERE code>=0 AND created<?", time.Now().Add(-time.Duration(s.limits.Logs)*24*time.Hour).Unix())
}
