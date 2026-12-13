package extensions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"offload.dev/offload/internal/model"
)

func releaseStore(t *testing.T, versions ...string) (Store, Releases) {
	t.Helper()
	dir := t.TempDir()
	key := dir + "/key"
	if err := Keygen(key); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	s := Store{Dir: dir, Index: dir + "/index", Key: read(key + ".pub"), Approve: func(string) bool { return true }}
	var entries Releases
	for _, version := range versions {
		b, err := Pack(pkg(t, strings.Replace(manifest, "version: 1.0.0", "version: "+version, 1)))
		if err != nil {
			t.Fatal(err)
		}
		file := dir + "/" + version + ".offload"
		if err = os.WriteFile(file, b, 0600); err != nil {
			t.Fatal(err)
		}
		if err = Sign(key, file); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, Entry{Name: "demo", ID: "test/demo", Version: version, URL: file, SHA256: model.Hash(b), Key: s.Key, Signature: read(file + ".sig")})
	}
	if err := os.WriteFile(s.Index, model.JSON(entries), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(key, s.Index); err != nil {
		t.Fatal(err)
	}
	all, err := s.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	return s, all
}

func TestSingleVersionLifecycle(t *testing.T) {
	s, all := releaseStore(t, "1.2.0", "1.10.0-beta.2", "1.10.0", "1.0.0")
	if latest := all.Latest(); len(latest) != 1 || latest[0].Version != "1.10.0" {
		t.Fatal(latest)
	}
	if v := all.Versions("demo"); len(v) != 4 || v[1].Version != "1.10.0-beta.2" {
		t.Fatal(v)
	}
	check := func(version string) {
		t.Helper()
		p, err := s.Load("demo")
		if err != nil || p.Metadata.Version != version {
			t.Fatal(p.Metadata, err)
		}
		files, _ := filepath.Glob(s.Dir + "/packages/*.offload")
		if len(files) != 1 || len(s.List()) != 1 {
			t.Fatal(files, s.List())
		}
	}
	if err := s.Install("demo@1.2.0", false, ""); err != nil {
		t.Fatal(err)
	}
	check("1.2.0")
	installed := s.Installed(s.List())
	s.MarkUpdates(installed, all)
	if installed["demo"].Update != "1.10.0" {
		t.Fatal(installed)
	}
	// Simulate older Offload clients leaving additional archives on disk.
	old := all[len(all)-1]
	b, err := os.ReadFile(old.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.Dir+"/packages/"+old.SHA256+".offload", b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("update", "demo"); err != nil {
		t.Fatal(err)
	}
	check("1.10.0")
	installed = s.Installed(s.List())
	s.MarkUpdates(installed, all)
	if installed["demo"].Update != "" {
		t.Fatal(installed)
	}
	s.Approve = func(string) bool { return false }
	if err = s.Manage("update", "demo"); err != nil {
		t.Fatal(err)
	}
	if err = s.Install("demo@1.0.0", false, ""); err == nil {
		t.Fatal("unapproved downgrade")
	}
	if err = s.Manage("rollback", "demo"); err == nil {
		t.Fatal("unapproved rollback")
	}
	check("1.10.0")
	s.Approve = func(string) bool { return true }
	if err = s.Manage("rollback", "demo"); err != nil {
		t.Fatal(err)
	}
	check("1.2.0")
	if err = os.WriteFile(all[0].URL, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("rollback", "demo"); err == nil {
		t.Fatal("restored modified release")
	}
	check("1.2.0")
	if err = s.Manage("remove", "demo"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(s.Dir + "/packages/*.offload")
	if len(files) != 0 || len(s.List()) != 0 {
		t.Fatal(files, s.List())
	}
	for _, e := range all {
		if _, err = os.Stat(e.URL); err != nil {
			t.Fatal("removed original package", err)
		}
	}
}

func TestUpdateSourceAndIdentity(t *testing.T) {
	s, all := releaseStore(t, "1.0.0", "2.0.0")
	if err := s.Install(all[1].URL, false, ""); err != nil {
		t.Fatal(err)
	}
	installed := s.Installed(s.List())
	s.MarkUpdates(installed, all)
	if installed["demo"].Update != "" {
		t.Fatal("switched local source")
	}
	if err := s.Install("demo@1.0.0", false, ""); err != nil {
		t.Fatal(err)
	}
	installed = s.Installed(s.List())
	all[0].ID = "other/demo"
	s.MarkUpdates(installed, all)
	if installed["demo"].Update != "" {
		t.Fatal("different publisher")
	}
	if newer("1.10.0-beta.1", "1.10.0") || newer("1.2.0", "1.10.0") {
		t.Fatal("offered downgrade")
	}
}

func TestCleanupScope(t *testing.T) {
	s, all := releaseStore(t, "1.0.0", "2.0.0")
	if err := s.Install("demo@1.0.0", false, ""); err != nil {
		t.Fatal(err)
	}
	other, err := Pack(pkg(t, strings.Replace(manifest, "test/demo", "test/other", 1)))
	if err != nil {
		t.Fatal(err)
	}
	source := s.Dir + "/other.offload"
	if err = os.WriteFile(source, other, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Install(source, false, ""); err != nil {
		t.Fatal(err)
	}
	link := s.Dir + "/packages/" + strings.Repeat("a", 64) + ".offload"
	if err = os.Symlink(all[0].URL, link); err != nil {
		t.Fatal(err)
	}
	// Simulate failure after staging, but before switching the active record.
	if err = os.Mkdir(s.file("demo")+".previous", 0700); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("update", "demo"); err == nil {
		t.Fatal("expected receipt failure")
	}
	if _, err = os.Stat(s.Dir + "/packages/" + all[0].SHA256 + ".offload"); !os.IsNotExist(err) {
		t.Fatal("stale staged copy", err)
	}
	if p, err := s.Load("demo"); err != nil || p.Metadata.Version != "1.0.0" {
		t.Fatal(p.Metadata, err)
	}
	if err = os.Remove(s.file("demo") + ".previous"); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("update", "demo"); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("remove", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Load("other"); err != nil {
		t.Fatal("other package damaged", err)
	}
	if _, err = os.Lstat(link); err != nil {
		t.Fatal("unmanaged symlink removed", err)
	}
	if _, err = os.Stat(source); err != nil {
		t.Fatal(err)
	}
}
