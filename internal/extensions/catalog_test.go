package extensions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestRepositoryLatestIsSeparateAndPublisherVerified(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "publisher.key")
	if err := Keygen(key); err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pack := func(version string) []byte {
		t.Helper()
		b, err := Pack(pkg(t, strings.Replace(manifest, "version: 1.0.0", "version: "+version, 1)))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	verifiedBytes := pack("1.0.0")
	verifiedPath := filepath.Join(dir, "verified.offload")
	if err := os.WriteFile(verifiedPath, verifiedBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(key, verifiedPath); err != nil {
		t.Fatal(err)
	}
	latestBytes := pack("1.1.0")
	latestPath := filepath.Join(dir, "latest.offload")
	if err := os.WriteFile(latestPath, latestBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(key, latestPath); err != nil {
		t.Fatal(err)
	}
	pub := read(key + ".pub")
	assetBase := "https://github.com"
	verifiedURL := assetBase + "/test/repo/releases/download/v1.0.0/extension.offload"
	versionPath := "/test/repo/releases/download/v1.1.0/"
	assets := map[string]string{
		"extension.offload":     assetBase + versionPath + "extension.offload",
		"extension.offload.sig": assetBase + versionPath + "extension.offload.sig",
		"publisher.pub":         assetBase + versionPath + "publisher.pub",
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/test/repo/releases" || r.URL.Query().Get("per_page") != "100" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"tag_name": "v1.1.0",
			"draft":    false,
			"assets": []map[string]string{
				{"name": "extension.offload", "browser_download_url": assets["extension.offload"]},
				{"name": "extension.offload.sig", "browser_download_url": assets["extension.offload.sig"]},
				{"name": "publisher.pub", "browser_download_url": assets["publisher.pub"]},
			},
		}})
	}))
	defer api.Close()

	entry := Entry{Name: "demo", ID: "test/demo", Version: "1.0.0", Description: "Example", Repository: "test/repo",
		URL: verifiedURL, SHA256: model.Hash(verifiedBytes), Key: pub, Signature: read(verifiedPath + ".sig")}
	index := filepath.Join(dir, "index")
	if err := os.WriteFile(index, model.JSON([]Entry{entry}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(key, index); err != nil {
		t.Fatal(err)
	}
	fetch := func(_ context.Context, source string) ([]byte, error) {
		switch source {
		case verifiedURL:
			return verifiedBytes, nil
		case assets["extension.offload"]:
			return latestBytes, nil
		case assets["extension.offload.sig"]:
			return []byte(read(latestPath + ".sig")), nil
		case assets["publisher.pub"]:
			return []byte(pub), nil
		}
		return os.ReadFile(source)
	}
	s := Store{
		Dir: dir, Index: index, Key: pub, GitHubAPI: api.URL + "/repos", GitHubDownloads: assetBase,
		Approve: func(string) bool { return true }, fetch: fetch,
	}
	all, err := s.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := all.VerifiedLatest("demo"); !ok || got.Version != "1.0.0" || got.LatestVersion != "1.1.0" {
		t.Fatalf("verified entry = %#v, %v", got, ok)
	}
	if got, ok := all.RepositoryLatest("demo"); !ok || !got.Unverified || !got.LatestIsNewer || got.Version != "1.1.0" {
		t.Fatalf("repository latest = %#v, %v", got, ok)
	}
	if got := all.Latest(); len(got) != 1 || got[0].Version != "1.0.0" {
		t.Fatalf("verified latest changed: %#v", got)
	}
	if err = s.Install("demo", false, ""); err != nil {
		t.Fatal(err)
	}
	installed := s.Installed(s.List())
	s.MarkUpdates(installed, all)
	if got := installed["demo"]; got.LatestVerified != "1.0.0" || got.Latest != "1.1.0" || !got.LatestIsNewer || got.Update != "" {
		t.Fatalf("installed release channels = %#v", got)
	}
	if p, err := s.Load("demo"); err != nil || p.Metadata.Version != "1.0.0" {
		t.Fatalf("default install = %#v, %v", p.Metadata, err)
	}
	if err = s.Install("demo@latest", false, ""); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load("demo"); err != nil || p.Metadata.Version != "1.1.0" {
		t.Fatalf("latest install = %#v, %v", p.Metadata, err)
	}
	if rec, err := s.Get("demo"); err != nil || rec.Source != "demo@latest" || rec.Repository != "test/repo" {
		t.Fatalf("latest receipt = %#v, %v", rec, err)
	}
	if err = s.Install("demo@1.0.0", false, ""); err != nil {
		t.Fatal(err)
	}
	if err = s.Manage("rollback", "demo"); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load("demo"); err != nil || p.Metadata.Version != "1.1.0" {
		t.Fatalf("latest rollback = %#v, %v", p.Metadata, err)
	}
	if err = os.WriteFile(latestPath+".sig", []byte(strings.Repeat("0", 128)), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Install("demo@latest", false, ""); err == nil || !strings.Contains(err.Error(), "publisher key or signature") {
		t.Fatalf("invalid latest signature accepted: %v", err)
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
