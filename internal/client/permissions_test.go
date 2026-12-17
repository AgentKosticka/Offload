package client

import (
	"os"
	"testing"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/workspace"
)

func TestPriorIntegrationApproval(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	o := options{dir: t.TempDir()}
	script := []byte("trusted script")
	pkg := extensions.Package{Files: map[string][]byte{"integration": script}}
	pkg.Metadata.ID = "test/native"
	pkg.Integration = &extensions.Integration{Script: "script", Append: map[string]string{"settings": "apply hook"}, Defaults: map[string]string{"properties": "cache=true"}}
	path := o.grantPath(root, pkg.Metadata.ID)
	if err = workspace.Atomic(path, []byte(model.Hash(script)+"\n"+model.Hash(model.JSON(pkg.Integration)))); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"script": string(script), "settings": "before\napply hook\n", "properties": "cache=true"} {
		if err = root.WriteFile(name, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := loadGrant(path, pkg)
	if err != nil || !g.Legacy {
		t.Fatal(g, err)
	}
	if _, err = o.revoke(root, g); err != nil {
		t.Fatal(err)
	}
	if _, err = root.Stat("script"); !os.IsNotExist(err) {
		t.Fatal("legacy script still present")
	}
	if b, _ := root.ReadFile("settings"); string(b) != "before" {
		t.Fatal(string(b))
	}
	if b, _ := root.ReadFile("properties"); string(b) != "cache=true" {
		t.Fatal("unowned preference removed")
	}
}

func TestUndoRejectsAmbiguousChanges(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = root.WriteFile("settings", []byte("hook\nhook\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = root.Symlink("settings", "alias"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"settings", "alias"} {
		if ok, err := undoChange(root, name, managedChange{Line: "hook"}); ok || err != nil {
			t.Fatal(ok, err)
		}
	}
}
