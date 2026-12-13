package workspace

import (
	"offload.dev/offload/internal/model"
	"os"
	"path/filepath"
	"testing"
)

func root(t *testing.T) *os.Root {
	r, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
func TestSelection(t *testing.T) {
	r := root(t)
	for _, p := range []string{"main", ".env.local", "id_ed25519", "dep.jar", "tool.jar", "private.key", "extra", ".netrc"} {
		r.WriteFile(p, []byte(p), 0755)
	}
	r.WriteFile(".gitignore", []byte("*.jar\n!tool.jar\n!.env.local\n"), 0600)
	r.WriteFile(".offloadignore", []byte("extra\n"), 0600)
	r.Symlink("main", "link")
	files, e := Scan(r, nil, "")
	if e != nil {
		t.Fatal(e)
	}
	if len(files) != 5 {
		t.Fatal(files)
	}
	for _, f := range files {
		if Sensitive(f.Path) || f.Path == "extra" || f.Path == "dep.jar" {
			t.Fatal(f)
		}
	}
	r.Symlink("../../outside", "escape")
	if _, e := Scan(r, nil, ""); e == nil {
		t.Fatal("link escape")
	}
}
func TestIncremental(t *testing.T) {
	base := t.TempDir()
	os.Mkdir(base+"/src", 0700)
	os.Mkdir(base+"/blobs", 0700)
	b := []byte("input")
	f := model.File{Path: "source/file", Hash: model.Hash(b), Mode: 0755, Size: int64(len(b))}
	os.WriteFile(base+"/blobs/"+f.Hash, b, 0600)
	if e := Apply(base, []model.File{f}); e != nil {
		t.Fatal(e)
	}
	p := base + "/src/source/file"
	i, _ := os.Stat(p)
	if i.Mode().Perm() != 0755 {
		t.Fatal("mode")
	}
	os.WriteFile(base+"/src/output", b, 0600)
	if e := Apply(base, []model.File{f}); e != nil {
		t.Fatal(e)
	}
	j, _ := os.Stat(p)
	if !os.SameFile(i, j) {
		t.Fatal("unchanged input rewritten")
	}
	f.Path = "moved"
	if e := Apply(base, []model.File{f}); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(p); !os.IsNotExist(e) {
		t.Fatal("stale input")
	}
	if _, e := os.Stat(base + "/src/output"); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(base+"/src/moved", []byte("other"), 0644); e != nil {
		t.Fatal(e)
	}
	if e := Apply(base, []model.File{f}); e != nil {
		t.Fatal(e)
	}
	got, _ := os.ReadFile(base + "/src/moved")
	if string(got) != "input" {
		t.Fatal("worker edit retained")
	}
}
func TestCollect(t *testing.T) {
	r := root(t)
	r.MkdirAll("build/bin", 0700)
	r.WriteFile("build/bin/a", []byte("x"), 0755)
	r.Symlink("/tmp", "build/bin/symlink")
	dest := t.TempDir()
	files, e := Collect(r.Name(), dest, []model.Artifact{{From: "build/bin/**", To: "dist/"}})
	if e != nil || len(files) != 1 || files[0].Path != filepath.Join("dist", "a") {
		t.Fatal(files, e)
	}
	if _, e = Collect(r.Name(), t.TempDir(), []model.Artifact{{From: "build/bin/a", To: "../escape"}}); e == nil {
		t.Fatal("traversal accepted")
	}
}
