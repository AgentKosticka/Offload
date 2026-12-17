package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/wire"
)

// Exercise the actual CLI and its SSH pipes without requiring a remote daemon.
func TestSSHHelper(t *testing.T) {
	if os.Getenv("OFFLOAD_TEST_SSH") == "" {
		return
	}
	c := wire.New(os.Stdin, os.Stdout)
	send := func(e model.Event) {
		if err := c.Send(e); err != nil {
			t.Fatal(err)
		}
	}
	helloData := `{"arch":"arm64","delta":true}`
	if os.Getenv("OFFLOAD_TEST_PTY") != "" {
		helloData = `{"arch":"arm64","delta":true,"pty":true,"stdin":true}`
	}
	send(model.Event{Kind: "hello", Code: model.Protocol, Data: json.RawMessage(helloData)})
	var q model.Request
	if err := c.Read(&q); err != nil {
		if err == io.EOF {
			os.Exit(0)
		}
		t.Fatal(err)
	}
	cancelled := filepath.Join(os.Getenv("OFFLOAD_HOME"), "cancelled")
	switch q.Op {
	case "cancel":
		if q.ID != "job1" {
			t.Fatal(q.ID)
		}
		if err := os.WriteFile(cancelled, nil, 0600); err != nil {
			t.Fatal(err)
		}
		send(model.Event{Kind: "done"})
		os.Exit(0)
	case "fetch-delta":
		data := []byte("result")
		f := model.File{Path: "artifact", Hash: model.Hash(data), Size: int64(len(data)), Mode: 0644}
		send(model.Event{Kind: "artifacts", Files: []model.File{f}})
		var paths []string
		if err := c.Read(&paths); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(os.Getenv("OFFLOAD_HOME"))
		if err != nil {
			t.Fatal(err)
		}
		var files []model.File
		if len(paths) > 0 {
			if err = root.WriteFile(f.Path, data, 0600); err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		if err = c.Upload(root, files); err != nil {
			t.Fatal(err)
		}
		root.Close()
		os.Exit(0)
	case "run":
		send(model.Event{Kind: "need", ID: "job1", Files: q.Files})
		tmp, err := os.MkdirTemp(os.Getenv("OFFLOAD_HOME"), "upload")
		if err != nil {
			t.Fatal(err)
		}
		dir, err := os.OpenRoot(tmp)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Receive(dir, q.Files, false); err != nil {
			t.Fatal(err)
		}
		dir.Close()
		send(model.Event{Kind: "accepted", ID: "job1"})
		if os.Getenv("TEST_SUCCESS") != "" {
			send(model.Event{Kind: "done", ID: "job1", Code: 0})
			os.Exit(0)
		}
		if os.Getenv("TEST_DETACH") != "" {
			os.Exit(0)
		}
	case "logs":
	case "jobs":
		send(model.Event{Kind: "done", Data: model.JSON([]model.Job{{ID: "job1", State: "failed", Exit: 17}})})
		os.Exit(0)
	default:
		t.Fatal(q.Op)
	}
	send(model.Event{Kind: "state", ID: "job1", Text: "running"})
	if os.Getenv("TEST_INTERRUPT") != "" {
		for range 500 {
			if _, err := os.Stat(cancelled); err == nil {
				send(model.Event{Kind: "done", ID: "job1", Code: 130, Text: "cancelled"})
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no cancel request")
	}
	if os.Getenv("OFFLOAD_TEST_PTY") != "" {
		if q.PTY {
			send(model.Event{Kind: "stdout", Text: fmt.Sprintf("init:%dx%d:%s\n", q.Rows, q.Cols, q.Term)})
		}
		var buf string
		for {
			var in model.Event
			if err := c.Read(&in); err != nil {
				break
			}
			switch in.Kind {
			case "stdin":
				text := in.Text
				if text == "" && len(in.Bytes) > 0 {
					text = string(in.Bytes)
				}
				send(model.Event{Kind: "stdout", Text: text})
				buf += text
				if q.PTY && strings.Contains(buf, "exit") {
					send(model.Event{Kind: "stderr", Text: "pty-err\n"})
					send(model.Event{Kind: "done", ID: "job1", Code: 0})
					os.Exit(0)
				}
			case "resize":
				send(model.Event{Kind: "stdout", Text: fmt.Sprintf("resize:%dx%d\n", in.Rows, in.Cols)})
			case "eof":
				send(model.Event{Kind: "stderr", Text: "err-end\n"})
				send(model.Event{Kind: "done", ID: "job1", Code: 0})
				os.Exit(0)
			}
		}
		os.Exit(0)
	}
	send(model.Event{Kind: "stdout", Text: "part"})
	send(model.Event{Kind: "stderr", Text: "err\n"})
	send(model.Event{Kind: "stdout", Bytes: []byte{0, 255, '\n'}})
	send(model.Event{Kind: "done", ID: "job1", Code: 17, Text: "failed"})
	os.Exit(0)
}

func fakeServer(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("OFFLOAD_HOME", tmp)
	t.Setenv("OFFLOAD_UI", "")
	t.Setenv("OFFLOAD_TEST_SSH", "1")
	t.Setenv("CI", "")
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_BINARY", exe)
	t.Setenv("PATH", tmp+":"+os.Getenv("PATH"))
	if err = os.WriteFile(filepath.Join(tmp, "ssh"), []byte(`#!/bin/sh
for last do :; done
case "$last" in
  *"offloadd bridge") exec "$TEST_BINARY" -test.run=^TestSSHHelper$ ;;
  "bash -c "*)
    if test -t 0; then
      echo "SSH owns terminal"
      read answer && test "$answer" = ok
    else
      echo "Batch SSH"
    fi ;;
  *"docker compose up"*) cat >/dev/null ;;
  *) exit 99 ;;
esac
`), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = Main([]string{"server", "add", "lab", "test@host"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err = os.WriteFile("source", []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}
}

func capture(t *testing.T, args ...string) (int, string, string, error) {
	t.Helper()
	tmp := t.TempDir()
	file := func(name string) *os.File {
		f, err := os.Create(filepath.Join(tmp, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	out, diagnostics := file("out"), file("err")
	defer func(a, b *os.File) { os.Stdout, os.Stderr = a, b }(os.Stdout, os.Stderr)
	os.Stdout, os.Stderr = out, diagnostics
	code, err := Main(args)
	read := func(f *os.File) string {
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return code, read(out), read(diagnostics), err
}

func TestOutputContract(t *testing.T) {
	fakeServer(t)
	code, out, diag, err := capture(t, "server", "list")
	if err != nil || code != 0 || out != "{\n  \"lab\": \"test@host\"\n}\n" || diag != "" {
		t.Fatal(code, out, diag, err)
	}
	for _, flag := range []string{"", "--quiet", "--json"} {
		t.Run(flag, func(t *testing.T) {
			args := []string{"--image", "test", "--", "run"}
			if flag != "" {
				args = append([]string{flag}, args...)
			}
			code, out, diag, err := capture(t, args...)
			if err != nil || code != 17 || strings.Contains(diag, "\x1b") {
				t.Fatal(code, diag, err)
			}
			if flag == "--json" {
				var kinds []string
				d := json.NewDecoder(strings.NewReader(out))
				for d.More() {
					var ev model.Event
					if err := d.Decode(&ev); err != nil {
						t.Fatal(err)
					}
					kinds = append(kinds, ev.Kind)
					if len(ev.Bytes) > 0 && !bytes.Equal(ev.Bytes, []byte{0, 255, '\n'}) {
						t.Fatal(ev.Bytes)
					}
				}
				if fmt.Sprint(kinds) != "[workspace accepted state stdout stderr stdout done]" || diag != "" {
					t.Fatal(out, diag)
				}
				return
			}
			if out != "part\x00\xff\n" {
				t.Fatalf("%q", out)
			}
			if flag == "--quiet" && diag != "err\n" || flag == "" && !strings.HasSuffix(diag, "state job1 running\nerr\ndone job1 failed\n") {
				t.Fatal(diag)
			}
		})
	}
	t.Setenv("TEST_DETACH", "1")
	code, out, diag, err = capture(t, "--quiet", "--detach", "--image", "test", "--", "run")
	if code != 0 || err != nil || out != "job1\n" || diag != "" {
		t.Fatal(code, out, diag, err)
	}
}

func TestPresentationFlags(t *testing.T) {
	fakeServer(t)
	t.Setenv("OFFLOAD_UI", "rich")
	for _, args := range [][]string{{"server", "list", "--ui=plain"}, {"--ui", "auto", "server", "list"}, {"--json", "server", "list"}, {"--quiet", "server", "list"}} {
		code, out, diag, err := capture(t, args...)
		if code != 0 || err != nil || !json.Valid([]byte(out)) || diag != "" {
			t.Fatal(args, code, out, diag, err)
		}
	}
	code, out, diag, err := capture(t, "server", "list")
	if code != 0 || err != nil || !strings.Contains(out, "● Default") || strings.Contains(out, "\x1b") || diag != "" {
		t.Fatal(code, out, diag, err)
	}
	code, out, diag, err = capture(t, "--image", "test", "--", "run")
	if code != 17 || err != nil || out != "part\x00\xff\n" || !strings.Contains(diag, "Exited 17") || strings.Contains(diag, "\x1b") {
		t.Fatal(code, out, diag, err)
	}
	code, out, diag, err = capture(t, "--ui=rich", "--local", "--", "sh", "-c", "printf '%s' \"$1\"; printf err >&2; exit 23", "sh", "--ui=plain")
	if code != 23 || err != nil || out != "--ui=plain" || diag != "err" {
		t.Fatal(code, out, diag, err)
	}
	for _, args := range [][]string{{"--ui=other", "version"}, {"jobs", "--watch", "--json"}, {"version", "--watch"}} {
		if code, _, _, err := capture(t, args...); code != 2 || err == nil {
			t.Fatal(args, code, err)
		}
	}
}

func TestNonInteractiveApproval(t *testing.T) {
	fakeServer(t)
	if err := os.WriteFile("offload.yaml", []byte("image: example\n"), 0644); err != nil {
		t.Fatal(err)
	}
	input, err := os.CreateTemp(t.TempDir(), "approval")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	input.WriteString("yes\n")
	input.Seek(0, 0)
	defer func(old *os.File) { os.Stdin = old }(os.Stdin)
	os.Stdin = input
	_, out, diag, err := capture(t, "plan", "--non-interactive", "--json", "--", "true")
	if err == nil || !strings.Contains(err.Error(), "approval required") || out != "" || diag != "" {
		t.Fatal(out, diag, err)
	}
	if pos, _ := input.Seek(0, io.SeekCurrent); pos != 0 {
		t.Fatal("read stdin")
	}
	code, out, diag, err := capture(t, "plan", "--non-interactive", "--yes", "--json", "--", "true")
	if code != 0 || err != nil || !json.Valid([]byte(out)) || diag != "" {
		t.Fatal(code, out, diag, err)
	}
	code, _, diag, err = capture(t, "setup", "dev@new", "--non-interactive", "--yes", "--image", "example")
	if code != 0 || err != nil || !strings.Contains(diag, "Batch SSH") {
		t.Fatal(code, diag, err)
	}
}

func TestFetchSummary(t *testing.T) {
	fakeServer(t)
	code, out, diag, err := capture(t, "fetch", "job1", "--ui=rich")
	if code != 0 || err != nil || out != "" || !strings.Contains(diag, "artifact  6 bytes") {
		t.Fatal(code, out, diag, err)
	}
	data, err := os.ReadFile("artifact")
	if err != nil || string(data) != "result" {
		t.Fatal(string(data), err)
	}
	code, out, diag, err = capture(t, "fetch", "job1", "--json")
	if code != 0 || err != nil || out != "{\"kind\":\"downloaded\",\"text\":\"0 files, 0 bytes\",\"id\":\"job1\"}\n" || diag != "" {
		t.Fatal(code, out, diag, err)
	}
}

func TestArgumentHelp(t *testing.T) {
	fakeServer(t)
	for _, tc := range []struct{ args, want string }{
		{"extension", "install [NAME[@VERSION|latest]]"},
		{"extension delete lab", "remove NAME"},
		{"unknown-action", "offload [options]"},
		{"extension install sample@invalid", "semantic version"},
		{"extension bind demo latest", "IMMUTABLE_IMAGE"},
		{"server add lab user@host/path", "add NAME USER@HOST"},
		{"extension new owner/pkg/path", "[PUBLISHER/]NAME"},
		{"extension sign key", "sign PRIVATE_KEY FILE"},
		{"extension list extra", "extension <command>"},
		{"server remove lab extra", "add NAME USER@HOST"},
		{"workspace unknown", "remove ID"},
		{"config set elsewhere value", "index-key"},
		{"logs", "logs JOB_ID"},
		{"jobs --bad-flag", "jobs [--watch]"},
		{"extension list --all-versions", "search [TEXT]"},
	} {
		code, out, _, err := capture(t, strings.Fields(tc.args)...)
		if code != 2 || err == nil || out != "" || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("%s => %d %q %v", tc.args, code, out, err)
		}
	}
	if err := validateSource("sample@latest"); err != nil {
		t.Fatal("latest channel rejected:", err)
	}
	if _, out, _, err := capture(t, "server", "list"); err != nil || !strings.Contains(out, "lab") {
		t.Fatal("invalid removal had side effects", out, err)
	}
	code, out, diag, err := capture(t, "extension", "--help")
	if code != 0 || out != "" || err != nil || !strings.Contains(diag, "rollback NAME") {
		t.Fatal(code, out, diag, err)
	}
	code, out, diag, err = capture(t, "--json", "extension", "oops")
	if code != 2 || out != "" || diag != "" || err == nil || strings.Contains(err.Error(), "DESCRIPTION") {
		t.Fatal(code, out, diag, err)
	}
}

func TestJSONStreamingAndPrompt(t *testing.T) {
	fakeServer(t)
	t.Setenv("OFFLOAD_TEST_PTY", "1")
	t.Setenv("COLUMNS", "100")
	t.Setenv("LINES", "30")
	if err := os.WriteFile("offload.yaml", []byte("image: test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	input, err := os.CreateTemp(t.TempDir(), "json-in")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	input.WriteString(`{"kind":"resize","rows":20,"cols":80}
{"kind":"stdin","text":"no"}
`)
	input.WriteString("{\"kind\":\"prompt\",\"text\":\"yes\"}\n")
	input.WriteString("{\"kind\":\"resize\",\"rows\":42,\"cols\":132}\n")
	input.WriteString("{\"kind\":\"stdin\",\"text\":\"hello editor\\n\"}\n")
	input.WriteString("{\"kind\":\"eof\"}\n")
	input.Seek(0, 0)
	defer func(old *os.File) { os.Stdin = old }(os.Stdin)
	os.Stdin = input

	code, out, diag, err := capture(t, "--json", "--pty", "--", "sh")
	if code != 0 || err != nil || diag != "" {
		t.Fatalf("code=%d err=%v diag=%q out=%q", code, err, diag, out)
	}
	for _, want := range []string{`"kind":"prompt"`, `"init:30x100:xterm-256color\n"`, `"resize:42x132\n"`, `"hello editor\n"`, `"err-end\n"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}

	// Non-PTY piped stdin + separate stdout/stderr.
	pipeIn, err := os.CreateTemp(t.TempDir(), "pipe-in")
	if err != nil {
		t.Fatal(err)
	}
	defer pipeIn.Close()
	pipeIn.WriteString("piped-data\n")
	pipeIn.Seek(0, 0)
	os.Stdin = pipeIn
	code, out, diag, err = capture(t, "--quiet", "--image", "test", "--", "cat")
	if code != 0 || err != nil || out != "piped-data\n" || diag != "err-end\n" {
		t.Fatalf("code=%d err=%v out=%q diag=%q", code, err, out, diag)
	}
}
