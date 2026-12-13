//go:build linux

package client

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
)

// Run in a child so Bubble Tea owns a real terminal and the parent can send
// keystrokes, including terminal-generated SIGINT, without affecting go test.
func TestCLIHelper(t *testing.T) {
	if os.Getenv("OFFLOAD_TEST_CLI") == "" {
		return
	}
	code, err := Main(os.Args[3:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 125
		}
	}
	os.Exit(code)
}

func terminal(t *testing.T, code int, args string, dialog ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("TEST_BINARY"), append([]string{"-test.run=^TestCLIHelper$", "--"}, strings.Fields(args)...)...)
	cmd.Env = append(os.Environ(), "OFFLOAD_TEST_CLI=1")
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	var output strings.Builder
	buf := make([]byte, 8192)
	pos := 0
	for {
		n, err := tty.Read(buf)
		output.Write(buf[:n])
		if len(dialog) > 0 && strings.Contains(output.String()[pos:], dialog[0]) {
			pos = output.Len()
			if _, err := tty.WriteString(dialog[1]); err != nil {
				t.Fatal(err)
			}
			dialog = dialog[2:]
		}
		if err != nil {
			break
		}
	}
	cmd.Wait()
	if ctx.Err() != nil || cmd.ProcessState.ExitCode() != code || len(dialog) > 0 {
		t.Fatalf("%s exit %d (want %d), pending %q, output %q", args, cmd.ProcessState.ExitCode(), code, dialog, output.String())
	}
	return output.String()
}

func TestTerminalModes(t *testing.T) {
	fakeServer(t)
	if out := terminal(t, 0, "version"); !strings.Contains(out, "◆ OFFLOAD") || !strings.Contains(out, "\x1b[") {
		t.Fatal(out)
	}
	for _, args := range []string{"version --ui=plain", "version --ui=rich --json", "version --quiet"} {
		if out := terminal(t, 0, args); !json.Valid([]byte(out)) {
			t.Fatal(out)
		}
	}
	if out := terminal(t, 0, "--help --ui=plain"); strings.Contains(out, "\x1b") || !strings.Contains(out, "-non-interactive") {
		t.Fatal(out)
	}
	t.Setenv("NO_COLOR", "1")
	if out := terminal(t, 0, "server list"); !strings.Contains(out, "Default") || strings.Contains(out, "\x1b") {
		t.Fatal(out)
	}
	if out := terminal(t, 125, "setup user@host --non-interactive"); !strings.Contains(out, "approval required") || strings.Contains(out, "Proceed?") {
		t.Fatal(out)
	}
	t.Setenv("CI", "true")
	if out := terminal(t, 0, "version"); !json.Valid([]byte(out)) {
		t.Fatal(out)
	}
}

func TestTerminalForms(t *testing.T) {
	fakeServer(t)
	terminal(t, 125, "setup", "SSH destination", "\x1b")
	terminal(t, 125, "setup dev@new --image test", "Proceed?", "\r")
	out := terminal(t, 0, "setup --image test", "SSH destination", "dev@new\r", "shift+tab", "builder\r", "toggle", "n", "Proceed?", "y", "SSH owns terminal", "ok\r")
	if !strings.Contains(out, "Connected to builder") {
		t.Fatal(out)
	}
	var config Config
	data, err := os.ReadFile(filepath.Join(os.Getenv("OFFLOAD_HOME"), "config.json"))
	if err != nil || json.Unmarshal(data, &config) != nil || config.Servers["builder"] != "dev@new" || config.Default != "lab" {
		t.Fatalf("%s: %v", data, err)
	}
	terminal(t, 0, "server", "Choose the default server", "\x1b[A\r")
	if !strings.Contains(terminal(t, 0, "config show --json"), `"Default": "builder"`) {
		t.Fatal("server selection was not saved")
	}
	terminal(t, 0, "init", "Worker image", "alpine\r")
	b, err := os.ReadFile("offload.yaml")
	if err != nil || string(b) != "image: alpine\n" {
		t.Fatal(string(b), err)
	}
}

func TestTerminalJobs(t *testing.T) {
	fakeServer(t)
	terminal(t, 0, "jobs --watch", "job1", "q")
	out := terminal(t, 17, "jobs --watch", "job1", "\r")
	if !strings.Contains(out, "part") || !strings.Contains(out, "Exited 17") {
		t.Fatal(out)
	}
	t.Setenv("TEST_INTERRUPT", "1")
	out = terminal(t, 130, "--image test -- run", "running", "\x03")
	if !strings.Contains(out, "cancelled") {
		t.Fatal(out)
	}
}

func TestTerminalCatalog(t *testing.T) {
	fakeServer(t)
	dir := os.Getenv("OFFLOAD_HOME")
	key, index := filepath.Join(dir, "testkey"), filepath.Join(dir, "catalog")
	pkg, err := filepath.Abs("extension.offload")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if code, _, diag, err := capture(t, args...); code != 0 || err != nil {
			t.Fatal(args, code, diag, err)
		}
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	run("extension", "new", "sample")
	run("extension", "pack", "sample")
	run("extension", "keygen", key)
	run("extension", "sign", key, pkg)
	entry := extensions.Entry{Name: "sample", ID: "community/sample", Version: "1.0.0", Description: "Example", URL: pkg, Key: read(key + ".pub"), Signature: read(pkg + ".sig"), SHA256: model.Hash([]byte(read(pkg)))}
	if err := os.WriteFile(index, model.JSON([]extensions.Entry{entry}), 0600); err != nil {
		t.Fatal(err)
	}
	run("extension", "sign", key, index)
	run("config", "set", "index", index)
	run("config", "set", "index-key", entry.Key)
	out := terminal(t, 0, "extension search", "sample", "\r")
	if !strings.Contains(out, "install sample@1.0.0") {
		t.Fatal(out)
	}
	out = terminal(t, 0, "extension install", "sample", "\r", "Proceed?", "y")
	if !strings.Contains(out, "Remote network") || !strings.Contains(out, entry.SHA256) || !strings.Contains(out, "Installed sample@1.0.0") {
		t.Fatal(out)
	}
	if got := terminal(t, 0, "extension list --json"); !strings.Contains(got, "\"sample\"") {
		t.Fatal(got)
	} else {
		var installed []struct {
			Name           string
			LatestVerified string
			Latest         string
		}
		if err = json.Unmarshal([]byte(got), &installed); err != nil || len(installed) != 1 || installed[0].LatestVerified != "1.0.0" || installed[0].Latest != "Unavailable" {
			t.Fatal(got, err)
		}
	}
	manifest := "sample/offload-extension.yaml"
	if err := os.WriteFile(manifest, []byte(strings.Replace(read(manifest), "version: 1.0.0", "version: 1.10.0", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	run("extension", "pack", "sample")
	newer := entry
	newer.Version = "1.10.0"
	newer.URL = filepath.Join(dir, "latest.offload")
	if err := os.Rename(pkg, newer.URL); err != nil {
		t.Fatal(err)
	}
	run("extension", "sign", key, newer.URL)
	newer.Signature = read(newer.URL + ".sig")
	newer.SHA256 = model.Hash([]byte(read(newer.URL)))
	if err := os.WriteFile(index, model.JSON([]extensions.Entry{entry, newer}), 0600); err != nil {
		t.Fatal(err)
	}
	run("extension", "sign", key, index)
	// The local package used by the first release must remain accessible.
	if err := os.WriteFile(pkg, []byte(read(filepath.Join(dir, "packages", entry.SHA256+".offload"))), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"extension list", "extension info sample", "extension search sample"} {
		out = terminal(t, 0, args)
		if !strings.Contains(out, "Update") || !strings.Contains(out, "1.10.0") {
			t.Fatalf("%s: %q", args, out)
		}
	}
	out = terminal(t, 0, "extension search sample")
	if !strings.Contains(out, "VERIFIED") || !strings.Contains(out, "LATEST") {
		t.Fatal(out)
	}
	out = terminal(t, 0, "extension search --json")
	var releases []struct {
		Name           string
		LatestVerified string
		Latest         string
	}
	if err = json.Unmarshal([]byte(out), &releases); err != nil || len(releases) != 1 || releases[0].Name != "sample" || releases[0].LatestVerified != "1.10.0" || releases[0].Latest != "Unavailable" {
		t.Fatal(out, err)
	}
	out = terminal(t, 0, "extension search --all-versions --json")
	var versions []struct {
		Name    string
		Version string
		State   string
	}
	if err = json.Unmarshal([]byte(out), &versions); err != nil || len(versions) != 2 {
		t.Fatal(out, err)
	}
	out = terminal(t, 0, "extension update sample --yes")
	if !strings.Contains(out, "1.0.0 → 1.10.0") {
		t.Fatal(out)
	}
	out = terminal(t, 0, "extension search", "sample", "\r", "Choose an older verified release", "\x1b[B\x1b[B\r", "Choose a version", "\r", "Proceed?", "y")
	if !strings.Contains(out, "Installed sample@1.0.0") {
		t.Fatalf("%q", out)
	}
	out = terminal(t, 0, "extension install", "sample", "\r", "Choose a version", "\r", "Proceed?", "y")
	if !strings.Contains(out, "Installed sample@1.10.0") {
		t.Fatal(out)
	}
	if err = os.Remove(index + ".sig"); err != nil {
		t.Fatal(err)
	}
	out = terminal(t, 0, "extension list")
	if !strings.Contains(out, "sample") || !strings.Contains(out, "Update check unavailable") {
		t.Fatal(out)
	}

}

func TestTerminalPTY(t *testing.T) {
	fakeServer(t)
	t.Setenv("OFFLOAD_TEST_PTY", "1")
	out := terminal(t, 0, "--image test -- sh", "init:24x80:xterm-256color", "hello\rexit\r")
	if !strings.Contains(out, "hello") || !strings.Contains(out, "pty-err") || !strings.Contains(out, "Job completed") {
		t.Fatal(out)
	}
}
