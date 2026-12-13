package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"offload.dev/offload/internal/model"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Docker struct{ Base string }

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
func (d Docker) Run(ctx context.Context, id, src string, p model.Plan, out, errw io.Writer) (int, error) {
	a := []string{"run", "--rm", "--name", "offload-" + id, "--user=0:0", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=512", "--network=" + p.Network, "--cpus=" + strconv.Itoa(p.Resources.CPUs), "--memory=" + strings.TrimSuffix(p.Resources.Memory, "GiB") + "g", "--mount", "type=bind,src=" + src + ",dst=/workspace"}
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
		args := append(append([]string{}, a...), "--workdir", filepath.Join("/workspace", s.Dir), "--entrypoint", s.Argv[0], p.Environment.Image)
		cmd := exec.CommandContext(ctx, "docker", append(args, s.Argv[1:]...)...)
		cmd.Stdout = out
		cmd.Stderr = errw
		cmd.WaitDelay = 3 * time.Second
		e := cmd.Run()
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
	if len(s.busy) > 0 {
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
