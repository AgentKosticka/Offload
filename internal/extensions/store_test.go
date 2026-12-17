package extensions

import (
	"archive/zip"
	"bytes"
	"offload.dev/offload/internal/model"
	"os"
	"strings"
	"testing"
)

const manifest = `apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/demo, version: 1.0.0, name: Demo, license: MIT}
compatibility: {core: ">=1.0.0 <2.0.0"}
environment: {image: "example@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
detect: {files: [example.txt]}
inputs:
  count: {type: integer, default: "1"}
actions:
  run:
    steps: [{argv: [echo, "{{inputs.count}}"]}]
`

func pkg(t *testing.T, src string) Package {
	p, e := Parse(map[string][]byte{"offload-extension.yaml": []byte(src), "LICENSE": []byte("MIT")}, false)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestInstall(t *testing.T) {
	dir := t.TempDir()
	s := Store{Dir: dir, Index: dir + "/index", Approve: func(string) bool { return true }}
	if err := Keygen(dir + "/k"); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	s.Key = read(dir + "/k.pub")
	b, e := Pack(pkg(t, manifest))
	if e != nil {
		t.Fatal(e)
	}
	f := dir + "/demo.offload"
	os.WriteFile(f, b, 0600)
	Sign(dir+"/k", f)
	x := Entry{Name: "demo", ID: "test/demo", Version: "1.0.0", URL: f, SHA256: model.Hash(b), Key: s.Key, Signature: read(f + ".sig")}
	os.WriteFile(s.Index, model.JSON([]Entry{x}), 0600)
	Sign(dir+"/k", s.Index)
	if e = s.Install("demo", false, ""); e != nil {
		t.Fatal(e)
	}
	root, _ := os.OpenRoot(dir)
	defer root.Close()
	root.WriteFile("example.txt", []byte("ok"), 0600)
	p, e := s.Select(root, "", "run")
	if e != nil {
		t.Fatal(e)
	}
	plan, _, e := p.Plan(root, "run", map[string]string{"count": "7"}, nil)
	if e != nil || plan.Steps[0].Argv[1] != "7" {
		t.Fatal(e, plan)
	}
	if _, _, e = p.Plan(root, "run", map[string]string{"count": "x"}, nil); e == nil {
		t.Fatal("invalid integer accepted")
	}
	b[12] ^= 1
	os.WriteFile(f, b, 0600)
	if e = s.Manage("update", "demo"); e == nil {
		t.Fatal("modified package")
	}
	os.WriteFile(s.Index, []byte("[]"), 0600)
	if _, e = s.Catalog(); e == nil {
		t.Fatal("modified index")
	}
}
func TestPolicy(t *testing.T) {
	for _, src := range []string{manifest + "permissions: {projectRead: [.env]}\n", strings.Replace(manifest, "<2.0.0", "<1.0.0", 1), manifest + "other: true\n", manifest + "    artifacts: [{from: a, to: secret}]\n"} {
		if _, e := Parse(map[string][]byte{"offload-extension.yaml": []byte(src)}, false); e == nil {
			t.Fatal(src)
		}
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	z.Create("../evil")
	z.Close()
	if _, e := Unpack(buf.Bytes()); e == nil {
		t.Fatal("archive traversal")
	}
}

func TestIntegrationPackage(t *testing.T) {
	files := map[string][]byte{"LICENSE": []byte("MIT"), "integration": []byte("native hook")}
	parse := func(spec string) (Package, error) {
		files["offload-extension.yaml"] = []byte(manifest + "integration: " + spec + "\n")
		return Parse(files, false)
	}
	p, err := parse("{script: gradle/hook.gradle, cache: .gradle/exchange}")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := Pack(p)
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := Unpack(archive)
	if err != nil || !bytes.Equal(unpacked.Files["integration"], files["integration"]) {
		t.Fatal(err)
	}
	for _, bad := range []string{"{script: ../outside}", "{script: .git/config}", "{script: hook, cache: .ssh}", "{script: hook, append: {hook: x}}", "{script: hook, defaults: {props: x}}"} {
		if _, err = parse(bad); err == nil {
			t.Fatal(bad)
		}
	}
	delete(files, "integration")
	if _, err = parse("{script: hook}"); err == nil {
		t.Fatal("missing integration")
	}
}
