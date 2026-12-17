package client

import (
	"offload.dev/offload/internal/model"
	"os"
	"strings"
	"testing"
)

func TestBuildLifecycle(t *testing.T) {
	fakeServer(t)
	t.Setenv("TEST_SUCCESS", "1")
	ext := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(ext+"/integration", "trusted package")
	write(ext+"/offload-extension.yaml", `apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/native, version: 1.0.0}
compatibility: {core: "*"}
detect: {files: [source]}
environment: {image: test}
permissions: {artifactWrite: [artifact]}
integration:
  script: native/script
  append: {source: load}
  defaults: {preferences: cache=true}
  cache: native/cache
sync: {exclude: [artifact, native/cache/]}
actions:
  build:
    steps: [{argv: [build]}]
    artifacts: [{from: artifact, to: artifact}]
    fresh: [artifact]
  clean:
    steps: [{argv: [clean]}]
    clean: [build]
`)
	run := func(args ...string) string {
		t.Helper()
		code, out, stderr, err := capture(t, args...)
		if code != 0 || err != nil {
			t.Fatalf("%v: %v %d %s %s", args, err, code, out, stderr)
		}
		return out
	}
	write("preferences", "cache = false")
	run("extension", "install", "--dev", ext, "--yes")
	run("plan", "build")
	if _, err := os.Stat("native/script"); !os.IsNotExist(err) {
		t.Fatal("plan edited project")
	}
	run("build", "--yes")
	for p, want := range map[string]string{"source": "test\nload\n", "native/script": "trusted package", "preferences": "cache = false", "artifact": "result"} {
		if b, _ := os.ReadFile(p); string(b) != want {
			t.Fatalf("%s: %s", p, b)
		}
	}
	if out := run("--json", "--pty", "build"); !strings.Contains(out, `"kind":"progress"`) || !strings.Contains(out, `"kind":"fresh","text":"Codebase up to date`) {
		t.Fatal(out)
	}
	fresh := func(want bool) {
		t.Helper()
		if got := strings.Contains(run("build"), "UP-TO-DATE"); got != want {
			t.Fatalf("fresh=%v, expected %v", got, want)
		}
	}
	if out := run("permissions", "list", "--json"); !strings.Contains(out, "test/native") {
		t.Fatal(out)
	}
	if _, _, _, err := capture(t, "permissions", "reset", "--non-interactive"); err == nil {
		t.Fatal("reset without approval")
	}
	run("permissions", "revoke", "native", "--yes")
	if _, err := os.Stat("native/script"); !os.IsNotExist(err) {
		t.Fatal("script left behind")
	}
	if b, _ := os.ReadFile("source"); string(b) != "test" {
		t.Fatal(string(b))
	}
	if b, _ := os.ReadFile("preferences"); string(b) != "cache = false" {
		t.Fatal(string(b))
	}
	if _, _, _, err := capture(t, "build", "--non-interactive"); err == nil {
		t.Fatal("reused revoked approval")
	}
	run("build", "--yes")
	t.Run("offline", func(t *testing.T) { t.Setenv("PATH", t.TempDir()); fresh(true) })
	write("header", "a")
	fresh(false)
	fresh(true)
	write("header", "b")
	t.Setenv("TEST_SUCCESS", "")
	if code, _, _, _ := capture(t, "build"); code != 17 {
		t.Fatal(code)
	}
	t.Setenv("TEST_SUCCESS", "1")
	write("header", "a")
	fresh(false)
	os.Remove("header")
	fresh(false)
	os.Remove("artifact")
	fresh(false)
	run("clean")
	if _, err := os.Stat("artifact"); !os.IsNotExist(err) {
		t.Fatal("clean left managed file")
	}
	fresh(false)
	write("artifact", "edited")
	run("clean")
	if b, _ := os.ReadFile("artifact"); string(b) != "edited" {
		t.Fatal("clean removed modified file")
	}
	write("native/script", "custom")
	if _, _, _, err := capture(t, "build", "--yes"); err == nil {
		t.Fatal("accepted modified script")
	}
	write("source", "test\nload\nnew user settings\n")
	write("offload.yaml", "extension: native\n")
	run("plan", "build", "--yes")
	if list := run("permissions", "list"); !strings.Contains(list, "offload.yaml") || !strings.Contains(list, "test/native") {
		t.Fatal(list)
	}
	t.Run("checkout isolation", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if list := run("permissions", "list", "--json"); strings.TrimSpace(list) != "[]" {
			t.Fatal(list)
		}
		run("permissions", "reset", "--yes")
	})
	if out := run("permissions", "reset", "--yes"); !strings.Contains(out, "Preserved modified script") {
		t.Fatal(out)
	}
	if b, _ := os.ReadFile("native/script"); string(b) != "custom" {
		t.Fatal(string(b))
	}
	if b, _ := os.ReadFile("source"); string(b) != "test\nnew user settings\n" {
		t.Fatal(string(b))
	}
	if out := run("permissions", "list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Fatal(out)
	}
	if _, _, _, err := capture(t, "plan", "build", "--non-interactive"); err == nil {
		t.Fatal("project trust was not reset")
	}
}

func TestNativeSeeds(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	root.Mkdir("cache", 0755)
	key := strings.Repeat("a", 32)
	for _, file := range []string{key, "gc.properties", strings.Repeat("b", 32)} {
		if err = root.WriteFile("cache/"+file, []byte(file), 0644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := seeds(root, "cache", []model.File{{Hash: model.Hash([]byte(key))}})
	if err != nil || len(files) != 1 || files[0].Path != "cache/"+strings.Repeat("b", 32) {
		t.Fatal(files, err)
	}
	if err = root.Symlink("cache", "alias"); err != nil {
		t.Fatal(err)
	}
	key32 := "48d0cfavpa84v3dhffjma54m839h7f9ek"
	for _, name := range []string{key32, key32 + ".tmp", "zzzz" + key32[4:]} {
		if err = root.WriteFile("cache/"+name, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	files, err = seeds(root, "cache", nil)
	if err != nil || len(files) != 3 || files[0].Path != "cache/"+key32 {
		t.Fatal(files, err)
	}
	if _, err = seeds(root, "alias", nil); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestRecoverInterruptedDownload(t *testing.T) {
	fakeServer(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// The first rename succeeded before the process died. The next job
	// produces different bytes, so simply skipping identical files won't help.
	home := os.Getenv("OFFLOAD_HOME")
	dir := home + "/downloads"
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pending := dir + "/" + model.Key(cwd) + ".pending"
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	prior := []byte("previous verified artifact")
	write("artifact", prior)
	write(pending, model.JSON(map[string]string{"artifact": model.Hash(prior)}))
	if code, _, _, err := capture(t, "fetch", "job1"); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if b, _ := os.ReadFile("artifact"); string(b) != "result" {
		t.Fatal(string(b))
	}
	if _, err = os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal("pending not committed")
	}
	write("artifact", []byte("user change"))
	write(pending, model.JSON(map[string]string{"artifact": model.Hash(prior)}))
	if _, _, _, err := capture(t, "fetch", "job1"); err == nil {
		t.Fatal("overwrote user changes")
	}
}

func TestClientIsolation(t *testing.T) {
	home := t.TempDir()
	id, err := clientNamespace(home)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := clientNamespace(home); err != nil || again != id {
		t.Fatal(again, err)
	}
	if other, err := clientNamespace(t.TempDir()); err != nil || other == id {
		t.Fatal(other, err)
	}
}
