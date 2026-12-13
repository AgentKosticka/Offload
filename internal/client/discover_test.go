package client

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func discoverForTest(t *testing.T, args ...string) discovery {
	t.Helper()
	code, out, diag, err := capture(t, append([]string{"--json", "--non-interactive", "--discover"}, args...)...)
	var d discovery
	if code != 0 || err != nil || diag != "" || json.Unmarshal([]byte(out), &d) != nil || d.Version != 1 {
		t.Fatalf("discovery: %d %q %q %v", code, out, diag, err)
	}
	return d
}

func TestDiscoverCommands(t *testing.T) {
	t.Chdir(t.TempDir())
	home := filepath.Join(t.TempDir(), "absent")
	t.Setenv("OFFLOAD_HOME", home)
	d := discoverForTest(t)
	if d.Installed == nil || d.Extensions == nil || len(d.Extensions)+len(d.Installed)+len(d.Warnings) != 0 {
		t.Fatalf("expected empty arrays, got %#v", d)
	}
	want := len(single)
	for _, specs := range groups {
		want += len(specs)
	}
	if len(d.Commands) != want {
		t.Fatalf("got %d commands, want %d", len(d.Commands), want)
	}
	var added bool
	for _, cmd := range d.Commands {
		if strings.Join(cmd.Args, " ") == "server add" {
			added = slices.Equal(cmd.Required, []string{"NAME", "USER@HOST"})
		}
	}
	if !added {
		t.Fatal("missing server add parameters")
	}
	for _, args := range [][]string{{"setup"}, {"extension", "new", "unexpected"}, {"--local", "--", "true"}, {"--", "true"}} {
		code, out, _, err := capture(t, append([]string{"--discover"}, args...)...)
		if code != 2 || err == nil || out != "" {
			t.Fatal(args, code, out, err)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("created a client directory during discovery")
	}
}

func TestDiscoverProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OFFLOAD_HOME", home)
	t.Chdir(t.TempDir())
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	install := func(name string) {
		t.Helper()
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
		write(name+"/offload-extension.yaml", `apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/`+name+`, version: 1.0.0}
compatibility: {core: "*"}
detect: {files: [marker]}
environment: {image: test}
inputs:
  mode: {type: string, default: fast, choices: [slow, fast]}
actions:
  verify-all: &step {steps: [{argv: [echo]}]}
  build: *step
  version: *step
`)
		if _, _, _, err := capture(t, "extension", "install", "--dev", name, "--yes"); err != nil {
			t.Fatal(err)
		}
	}
	install("one")
	install("two")
	d := discoverForTest(t)
	if !slices.Equal(d.Installed, []string{"one", "two"}) || len(d.Extensions)+len(d.Warnings) != 0 {
		t.Fatal(d.Installed, d.Extensions, d.Warnings)
	}
	write("marker", "")
	d = discoverForTest(t)
	if len(d.Extensions) != 2 || d.Extensions[0].Name != "one" || d.Extensions[1].Name != "two" {
		t.Fatal(d.Extensions, d.Warnings)
	}
	for _, ext := range d.Extensions {
		if !slices.Equal(ext.Actions, []string{"build", "verify-all"}) || !slices.Equal(ext.Inputs["mode"].Choices, []string{"slow", "fast"}) {
			t.Fatal(ext)
		}
	}
	if err := os.Remove("marker"); err != nil {
		t.Fatal(err)
	}
	write("offload.yaml", "extension: two\ninputs: {mode: private-value}\n")
	config := filepath.Join(home, "config.json")
	original := `{"Trust":{},"Servers":{"lab":"unreachable"},"Default":"lab"}`
	write(config, original)
	for _, name := range []string{"two", "one"} {
		var args []string
		if name == "one" {
			args = []string{"--extension", name}
		}
		d = discoverForTest(t, args...)
		b, _ := json.Marshal(d)
		if len(d.Extensions) != 1 || d.Extensions[0].Name != name || bytes.Contains(b, []byte("private-value")) {
			t.Fatal(d.Extensions, d.Warnings)
		}
	}
	if b, err := os.ReadFile(config); err != nil || string(b) != original {
		t.Fatal("changed project trust or server config", err)
	}
	if _, err := os.Stat(filepath.Join(home, "inventory")); !os.IsNotExist(err) {
		t.Fatal("scanned the workspace")
	}
	if _, _, _, err := capture(t, "--non-interactive", "plan", "build"); err == nil || !strings.Contains(err.Error(), "approval required") {
		t.Fatal("discovery bypassed project approval", err)
	}
	write("offload.yaml", "extension: absent\n")
	if d = discoverForTest(t); len(d.Extensions) != 0 || len(d.Warnings) == 0 || len(d.Commands) == 0 {
		t.Fatal("missing extension should leave built-in commands available")
	}
}
