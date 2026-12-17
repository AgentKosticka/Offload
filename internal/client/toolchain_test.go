package client

import (
	"bufio"
	"bytes"
	"offload.dev/offload/internal/workspace"
	"os"
	"strings"
	"testing"
	"time"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/ui"
	"offload.dev/offload/internal/wire"
)

func TestCompilerAgreement(t *testing.T) {
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	different := host
	different.Fingerprint = model.Hash([]byte("other headers"))
	otherTarget := host
	otherTarget.Target = "aarch64-linux-gnu"
	digest := model.Hash([]byte("sdk"))
	for _, tc := range []struct {
		name              string
		worker            toolchain.Identity
		pin, cached, want string
	}{
		{"native", host, digest, "", "native"},
		{"different headers", different, "", "", ""},
		{"cached", different, digest, digest, digest},
		{"image pin", different, digest, digest, digest},
		{"strict image pin", different, digest, digest, ""},
		{"wrong archive", different, digest, "", ""},
		{"wrong target", otherTarget, digest, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in, out bytes.Buffer
			kind := "gcc-offer"
			if tc.worker == host {
				kind = "gcc-match"
			}
			wire.Write(&in, model.Event{Kind: "progress", Text: "Checking worker cache"})
			wire.Write(&in, model.Event{Kind: kind, Data: model.JSON(tc.worker)})
			wire.Write(&in, model.Event{Kind: "gcc-archive", Files: []model.File{{Path: "gcc.tar.gz", Hash: model.Hash(nil)}}})
			s := &session{Conn: wire.New(&in, &out), hello: model.Event{Data: []byte(`{"toolchains":["gcc"]}`)}}
			renderer, err := ui.New(ui.Options{Quiet: true})
			if err != nil {
				t.Fatal(err)
			}
			o := options{ui: renderer}
			base := t.TempDir()
			c := toolChoice{id: "gcc", provider: toolchain.Lookup("gcc"), base: base, selector: base + "/selected/project", host: host, selected: host, digest: tc.cached}
			if tc.cached != "" {
				c.localSDK = tc.worker
			}
			req := model.Request{Op: "run", Files: []model.File{{Path: "should-never-be-sent"}}}
			req.Plan.Environment.Image = "demo@sha256:" + strings.Repeat("a", 64)
			spec := &extensions.ToolchainSpec{RequireMatch: true, Archive: tc.pin}
			if strings.HasSuffix(tc.name, "image pin") {
				spec.ImageArchives = map[string]string{req.Plan.Environment.Image: digest}
				spec.RequireHostVersion = tc.name == "strict image pin"
			}
			err = o.negotiateToolchain(s, &req, &c, spec)
			if spec.ImageArchives != nil {
				var offer model.Request
				if e := wire.New(bytes.NewReader(out.Bytes()), &bytes.Buffer{}).Read(&offer); e != nil || offer.Compiler != nil || offer.PreferredCompiler != nil {
					t.Fatal(e, offer)
				}
			}
			if bytes.Contains(out.Bytes(), []byte("should-never-be-sent")) {
				t.Fatal("preflight included workspace")
			}
			b, readErr := os.ReadFile(c.selector)
			if tc.want == "" {
				if err == nil || !os.IsNotExist(readErr) || req.Toolchains != nil {
					t.Fatal(err, readErr, req.Compiler)
				}
			} else if err != nil || string(b) != tc.want || req.Toolchains["gcc"] != tc.worker {
				t.Fatalf("%v %q %v", err, b, req.Compiler)
			}
		})
	}
}

func TestCompilerDecisionSurvivesProcessRestart(t *testing.T) {
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	fallback := host
	fallback.Version = "11.4.0"
	home := t.TempDir()
	req := model.Request{Workspace: "checkout"}
	req.Plan.Network = "bridge"
	req.Plan.Environment.Image = "demo@sha256:" + strings.Repeat("a", 64)
	spec := &extensions.ToolchainSpec{RequireMatch: true, Archive: model.Hash([]byte("sdk"))}
	newClient := func() *options { return &options{dir: home, server: "worker"} }
	c := toolChoice{id: "gcc", provider: toolchain.Lookup("gcc"), host: host, localSDK: fallback, digest: spec.Archive}
	newClient().loadDecision(&c, req, spec)
	if err := workspace.Atomic(c.decision, model.JSON(fallback)); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-365 * 24 * time.Hour)
	if err := os.Chtimes(c.decision, old, old); err != nil {
		t.Fatal(err)
	}
	check := func(o *options, want bool) {
		t.Helper()
		o.loadDecision(&c, req, spec)
		if (c.preferred != nil) != want || want && *c.preferred != fallback {
			t.Fatal(c)
		}
	}
	check(newClient(), true)
	o := newClient()
	o.reselectCompiler = true
	check(o, false)
	req.Plan.Network = "none"
	check(newClient(), false)
	req.Plan.Network = "bridge"
	spec.RequireMatch = false
	check(newClient(), false)
	spec.RequireMatch = true
	c.host.Fingerprint = model.Hash([]byte("changed headers"))
	check(newClient(), false)
	c.host = host
	c.digest = ""
	check(newClient(), false)
}

func TestCompilerPicker(t *testing.T) {
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	cached := host
	cached.Version = "12.3.0"
	native := host
	native.Version = "11.4.0"
	menu := model.CompilerMenu{Download: true, Cached: []toolchain.Identity{cached}, Image: &native}
	for input, want := range map[string]toolchain.Identity{"1": host, "2": cached, "3": native, "": {}} {
		o := options{ui: &ui.Renderer{}, stdin: bufio.NewReader(strings.NewReader(input + "\n"))}
		got, err := o.chooseCompiler(menu, host, "GCC")
		if input == "" {
			if err == nil {
				t.Fatal("did not cancel")
			}
		} else if err != nil || got != want {
			t.Fatal(input, got, err)
		}
	}
}

func TestRequireHostRejectsPinnedFallback(t *testing.T) {
	host := toolchain.Identity{Version: "15.3.0", Target: "x86_64-linux-gnu", Fingerprint: model.Hash([]byte("headers"))}
	native := host
	native.Version = "11.4.0"
	var in, out bytes.Buffer
	wire.Write(&in, model.Event{Kind: "gcc-offer", Data: model.JSON(native)})
	s := &session{Conn: wire.New(&in, &out), hello: model.Event{Data: []byte(`{"toolchains":["gcc"]}`)}}
	renderer, _ := ui.New(ui.Options{Quiet: true})
	o := options{ui: renderer}
	spec := extensions.ToolchainSpec{RequireHostVersion: true, RequireMatch: true, Archive: model.Hash([]byte("sdk"))}
	c := toolChoice{id: "gcc", provider: toolchain.Lookup("gcc"), host: host, preferred: &native, localSDK: native, digest: spec.Archive, selector: t.TempDir() + "/selector"}
	req := model.Request{Op: "run"}
	err := o.negotiateToolchain(s, &req, &c, &spec)
	if err == nil || !strings.Contains(err.Error(), "No fallback") || len(req.Toolchains) != 0 {
		t.Fatal(err, req.Toolchains)
	}
	var offer model.Request
	if err := wire.New(&out, nil).Read(&offer); err != nil || !offer.RequireHostVersion || offer.ChooseCompiler || offer.PreferredCompiler != nil {
		t.Fatal(err, offer)
	}
	if _, err := os.Stat(c.selector); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
