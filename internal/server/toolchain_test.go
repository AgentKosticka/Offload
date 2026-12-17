package server

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
)

type gccMock struct {
	toolchain.Provider
	mock
	compiler toolchain.Identity
}

func (m gccMock) Native(context.Context, string) (toolchain.Identity, error) { return m.compiler, nil }
func (m gccMock) Export(_ context.Context, _ string, w io.Writer) error {
	_, e := io.WriteString(w, "archive")
	return e
}

func TestGCCBeforeSubmission(t *testing.T) {
	gcc := toolchain.Identity{Version: "13.2.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	other := gcc
	other.Fingerprint = model.Hash([]byte("different headers"))
	image := "demo@sha256:" + strings.Repeat("a", 64)
	s := testServer(t, gccMock{compiler: gcc})
	s.providers["gcc"] = s.runner.(gccMock)
	offer := model.Request{Op: "negotiate-gcc", Compiler: &other}
	offer.Plan.Environment.Image = image
	run := request()
	run.Plan.Environment.Image = image
	run.Compiler = &gcc
	for _, change := range []string{"compiler", "image", "missing"} {
		c := dial(t, s, offer)
		if ev := read(t, c); ev.Kind != "gcc-offer" {
			t.Fatal(ev)
		}
		wrong := run
		switch change {
		case "compiler":
			wrong.Compiler = &other
		case "image":
			wrong.Plan.Environment.Image = "other"
		case "missing":
			wrong.Compiler = nil
		}
		if err := c.Send(wrong); err != nil {
			t.Fatal(err)
		}
		if ev := read(t, c); ev.Kind != "error" {
			t.Fatal(ev)
		}
		if jobs, err := s.list(""); err != nil || len(jobs) != 0 {
			t.Fatal(jobs, err)
		}
	}
	c := dial(t, s, offer)
	if ev := read(t, c); ev.Kind != "gcc-offer" {
		t.Fatal(ev)
	}
	if err := c.Send(model.Request{Op: "gcc-archive"}); err != nil {
		t.Fatal(err)
	}
	ev := read(t, c)
	if ev.Kind != "gcc-archive" || len(ev.Files) != 1 {
		t.Fatal(ev)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = c.Receive(root, ev.Files, false); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.list(""); err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
	if err = c.Send(run); err != nil {
		t.Fatal(err)
	}
	if ev = read(t, c); ev.Kind != "need" {
		t.Fatal(ev)
	}
	if err = c.Upload(root, nil); err != nil {
		t.Fatal(err)
	}
	for ev.Kind != "done" {
		ev = read(t, c)
		if ev.Kind == "error" {
			t.Fatal(ev)
		}
	}
	offer.Compiler = &gcc
	c = dial(t, s, offer)
	if ev = read(t, c); ev.Kind != "gcc-match" {
		t.Fatal(ev)
	}
}

type provisioningMock struct {
	gccMock
	candidate toolchain.Identity
	downloads int
	failure   error
	mounted   chan string
}

func (m *provisioningMock) Fetch(_ context.Context, _, dir string, _ toolchain.Identity, _ func(string)) error {
	m.downloads++
	if err := os.WriteFile(dir+"/driver", []byte("driver"), 0600); err != nil {
		return err
	}
	return m.failure
}
func (m *provisioningMock) ProbeCached(_ context.Context, _, dir string) (toolchain.Identity, error) {
	_, err := os.Stat(dir + "/driver")
	return m.candidate, err
}
func (m *provisioningMock) Run(ctx context.Context, id, src string, p model.Plan, opts RunIO) (int, error) {
	m.mounted <- p.ToolchainCaches["gcc"]
	return m.mock.Run(ctx, id, src, p, opts)
}

func TestSharedCompilerCache(t *testing.T) {
	want := toolchain.Identity{Version: "12.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	image := "demo@sha256:" + strings.Repeat("a", 64)
	m := &provisioningMock{candidate: want, mounted: make(chan string, 1)}
	m.compiler = want
	m.compiler.Version = "11.4.0"
	s := testServer(t, m)
	s.providers["gcc"] = m
	ctx := context.Background()
	if _, err := (workerTool{s, "gcc", m}).acquireCompiler(ctx, image, want, false, func(string) {}); err == nil || m.downloads != 0 {
		t.Fatal("offline cold fill")
	}
	key, err := (workerTool{s, "gcc", m}).acquireCompiler(ctx, image, want, true, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	stale := s.compilerDir("gcc-11.1.0-old")
	regular := s.compilerDir("build")
	for _, dir := range []string{regular, stale, s.compilerDir(key)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	run := request()
	run.Compiler = &want
	run.Plan.Environment.Image = image
	offer := run
	offer.Op = "negotiate-gcc"
	c := dial(t, s, offer)
	if ev := read(t, c); ev.Kind != "gcc-match" {
		t.Fatal(ev)
	}
	if _, err := s.storage("cache prune", ""); err == nil {
		t.Fatal("pruned during negotiation")
	}
	if err := c.Send(run); err != nil {
		t.Fatal(err)
	}
	if ev := read(t, c); ev.Kind != "need" {
		t.Fatal(ev)
	}
	if err := c.Upload(nil, nil); err != nil {
		t.Fatal(err)
	}
	for {
		ev := read(t, c)
		if ev.Kind == "error" {
			t.Fatal(ev)
		}
		if ev.Kind == "done" {
			break
		}
	}
	if got := <-m.mounted; got != key || m.downloads != 1 {
		t.Fatal(got, m.downloads)
	}
	for i := 0; i < 100; i++ {
		s.Maintain()
		if _, err := os.Stat(stale); os.IsNotExist(err) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	names, err := s.storage("cache list", "")
	if err != nil || !slices.Equal(names.([]string), []string{key}) {
		t.Fatal(names, err)
	}
}

func TestFailedCompilerFill(t *testing.T) {
	want := toolchain.Identity{Version: "13.2.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	for _, failure := range []error{io.ErrUnexpectedEOF, nil} {
		m := &provisioningMock{candidate: want, failure: failure}
		m.candidate.Fingerprint = model.Hash([]byte("wrong"))
		s := testServer(t, m)
		s.providers["gcc"] = m
		for range 2 {
			if _, err := (workerTool{s, "gcc", m}).acquireCompiler(context.Background(), "image", want, true, func(string) {}); err == nil {
				t.Fatal("published incomplete or incompatible SDK")
			}
		}
		entries, err := os.ReadDir(s.base + "/cache")
		if err != nil || len(entries) != 0 || m.downloads != 2 {
			t.Fatal(entries, err, m.downloads)
		}
	}
}

func TestCompilerChoicesAndSavedFallback(t *testing.T) {
	image := "demo@sha256:" + strings.Repeat("a", 64)
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	native, cached := host, host
	native.Version = "11.4.0"
	cached.Version = "12.3.0"
	m := &provisioningMock{gccMock: gccMock{compiler: native}, candidate: cached}
	s := testServer(t, m)
	s.providers["gcc"] = m
	key, err := (workerTool{s, "gcc", m}).acquireCompiler(context.Background(), image, cached, true, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	offer := model.Request{Op: "negotiate-gcc", Compiler: &host, ChooseCompiler: true}
	offer.Plan.Environment.Image = image
	offer.Plan.Network = "bridge"
	c := dial(t, s, offer)
	ev := read(t, c)
	var menu model.CompilerMenu
	if ev.Kind != "gcc-options" || json.Unmarshal(ev.Data, &menu) != nil || menu.Image == nil || *menu.Image != native || !menu.Download || !slices.Equal(menu.Cached, []toolchain.Identity{cached}) || m.downloads != 1 {
		t.Fatal(ev, menu, m.downloads)
	}
	if err = c.Send(model.Request{Op: "gcc-select", Compiler: &cached}); err != nil {
		t.Fatal(err)
	}
	if ev = read(t, c); ev.Kind != "gcc-offer" || string(ev.Data) != string(model.JSON(cached)) {
		t.Fatal(ev)
	}
	offer.PreferredCompiler = &cached
	if ev = read(t, dial(t, s, offer)); ev.Kind != "gcc-offer" || string(ev.Data) != string(model.JSON(cached)) {
		t.Fatal(ev)
	}
	if err = os.RemoveAll(s.compilerDir(key)); err != nil {
		t.Fatal(err)
	}
	if ev = read(t, dial(t, s, offer)); ev.Kind != "gcc-options" {
		t.Fatal(ev)
	}
	offer.ChooseCompiler = false
	offer.PreferredCompiler = &native
	if ev = read(t, dial(t, s, offer)); ev.Kind != "gcc-offer" || m.downloads != 1 {
		t.Fatal(ev, m.downloads)
	}
	offer.ChooseCompiler = true
	offer.PreferredCompiler = nil
	c = dial(t, s, offer)
	if ev = read(t, c); ev.Kind != "gcc-options" {
		t.Fatal(ev)
	}
	if err = c.Send(model.Request{Op: "gcc-select", Compiler: &host}); err != nil {
		t.Fatal(err)
	}
	if ev = read(t, c); ev.Kind != "gcc-options" || json.Unmarshal(ev.Data, &menu) != nil || menu.Download || m.downloads != 2 {
		t.Fatal(ev, m.downloads)
	}
}

func (gccMock) Name() string { return "GCC" }

func TestMultipleProvidersBeforeDispatch(t *testing.T) {
	first := toolchain.Identity{Version: "13.2.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	second := toolchain.Identity{Version: "2026-beta", Target: "portable", Fingerprint: model.Hash([]byte("runtime"))}
	s := testServer(t, mock{})
	s.providers["gcc"] = gccMock{compiler: first}
	s.providers["fixture"] = gccMock{compiler: second}
	image := "demo@sha256:" + strings.Repeat("a", 64)
	for _, change := range []string{"unknown", "duplicate", "missing", "changed", "valid"} {
		offer := model.Request{Op: "negotiate-toolchain", Provider: "gcc", Compiler: &first}
		offer.Plan.Environment.Image = image
		c := dial(t, s, offer)
		if ev := read(t, c); ev.Kind != "gcc-match" {
			t.Fatal(ev)
		}
		offer.Provider = "fixture"
		offer.Compiler = &second
		if change == "unknown" {
			offer.Provider = "unknown"
		}
		if change == "duplicate" {
			offer.Provider = "gcc"
		}
		if err := c.Send(offer); err != nil {
			t.Fatal(err)
		}
		ev := read(t, c)
		if change == "unknown" || change == "duplicate" {
			if ev.Kind != "error" {
				t.Fatal(ev)
			}
			continue
		}
		if ev.Kind != "fixture-match" {
			t.Fatal(ev)
		}
		run := request()
		run.Plan.Environment.Image = image
		run.Toolchains = map[string]toolchain.Identity{"gcc": first, "fixture": second}
		if change == "missing" {
			delete(run.Toolchains, "gcc")
		}
		if change == "changed" {
			run.Toolchains["fixture"] = first
		}
		if err := c.Send(run); err != nil {
			t.Fatal(err)
		}
		ev = read(t, c)
		if change != "valid" {
			if ev.Kind != "error" {
				t.Fatal(ev)
			}
			continue
		}
		if ev.Kind != "need" {
			t.Fatal(ev)
		}
		if err := c.Upload(nil, nil); err != nil {
			t.Fatal(err)
		}
		for ev.Kind != "done" {
			ev = read(t, c)
			if ev.Kind == "error" {
				t.Fatal(ev)
			}
		}
		if ev.Code != 0 {
			t.Fatal(ev)
		}
	}
}

func TestRequireHostVersion(t *testing.T) {
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	native := host
	native.Version = "11.4.0"
	image := "demo@sha256:" + strings.Repeat("a", 64)
	m := &provisioningMock{gccMock: gccMock{compiler: native}, candidate: host}
	s := testServer(t, m)
	s.providers["gcc"] = m
	offer := model.Request{Op: "negotiate-toolchain", Provider: "gcc", RequireHostVersion: true, Compiler: &host, ChooseCompiler: true, PreferredCompiler: &native}
	offer.Plan.Environment.Image = image
	check := func(want string, count int) {
		t.Helper()
		ev := read(t, dial(t, s, offer))
		if ev.Kind != want || m.downloads != count {
			t.Fatal(ev, m.downloads)
		}
		if want == "gcc-match" && string(ev.Data) != string(model.JSON(host)) {
			t.Fatal(ev)
		}
	}
	check("error", 0)
	offer.Plan.Network = "bridge"
	m.candidate.Fingerprint = model.Hash([]byte("wrong headers"))
	check("error", 1)
	m.candidate = host
	check("gcc-match", 2)
	offer.Plan.Network = "none"
	check("gcc-match", 2)
	if jobs, err := s.list(""); err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
}

func (gccMock) ExportSysroot(_ context.Context, _ string, w io.Writer) error {
	_, err := io.WriteString(w, "sdk-with-runtime")
	return err
}

func TestSeparateSysrootArchives(t *testing.T) {
	g := toolchain.Identity{Version: "11.4.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	s := testServer(t, gccMock{compiler: g})
	s.providers["gcc"] = s.runner.(gccMock)
	offer := model.Request{Op: "negotiate-toolchain", Provider: "gcc", Compiler: &g}
	offer.Plan.Environment.Image = "demo@sha256:" + strings.Repeat("a", 64)
	for _, extended := range []bool{false, true, true, false} {
		c := dial(t, s, offer)
		if ev := read(t, c); ev.Kind != "gcc-match" {
			t.Fatal(ev)
		}
		if err := c.Send(model.Request{Op: "gcc-archive", Sysroot: extended}); err != nil {
			t.Fatal(err)
		}
		ev := read(t, c)
		want := "archive"
		if extended {
			want = "sdk-with-runtime"
		}
		if ev.Kind != "gcc-archive" || len(ev.Files) != 1 || ev.Files[0].Hash != model.Hash([]byte(want)) {
			t.Fatal(ev)
		}
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Receive(root, ev.Files, false); err != nil {
			t.Fatal(err)
		}
		root.Close()
	}
}
