package extensions

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Masterminds/semver/v3"
	"io"
	"net/http"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/workspace"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const sizeLimit = 24 << 20

//go:embed index.pub
var IndexKey string
var IndexURL = "https://raw.githubusercontent.com/AgentKosticka/offload-index/main/index.json"

type Entry struct{ Name, ID, Version, Description, URL, SHA256, Key, Signature string }
type Record struct {
	Source, Path, Version, Digest string
	Dev                           bool
	Permissions                   Permissions
	Images                        []string
}
type Store struct {
	Dir, Index, Key string
	Approve         func(string) bool
	InstallPrompt   func(id string, record Record) string
}

func (s Store) file(name string) string { return filepath.Join(s.Dir, "extensions", name+".json") }
func (s Store) List() []string {
	files, _ := os.ReadDir(filepath.Join(s.Dir, "extensions"))
	var names []string
	for _, f := range files {
		if name, ok := strings.CutSuffix(f.Name(), ".json"); ok && !f.IsDir() {
			names = append(names, name)
		}
	}
	return names
}
func (s Store) Get(name string) (Record, error) {
	var r Record
	if !model.Name.MatchString(name) {
		return r, errors.New("invalid extension name")
	}
	b, e := os.ReadFile(s.file(name))
	if e == nil {
		e = json.Unmarshal(b, &r)
	}
	return r, e
}
func (s Store) Load(name string) (Package, error) {
	r, e := s.Get(name)
	if e != nil {
		return Package{}, e
	}
	if r.Dev {
		p, e := Directory(r.Path, true)
		if e == nil && !bytes.Equal(model.JSON(p.Permissions), model.JSON(r.Permissions)) {
			return Package{}, errors.New("development permissions changed, reinstall")
		}
		return p, e
	}
	b, e := os.ReadFile(r.Path)
	if e != nil {
		return Package{}, e
	}
	if model.Hash(b) != r.Digest {
		return Package{}, errors.New("installed package modified")
	}
	return Unpack(b)
}
func (s Store) Select(root *os.Root, explicit, action string) (Package, error) {
	if explicit != "" {
		return s.Load(explicit)
	}
	var matches []string
	for _, n := range s.List() {
		p, e := s.Load(n)
		if e != nil {
			return Package{}, e
		}
		if _, ok := p.Actions[action]; !ok {
			continue
		}
		ok, e := p.Matches(root)
		if e != nil {
			return Package{}, e
		}
		if ok {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return Package{}, fmt.Errorf("matched %v for %q, install or select one with --extension", matches, action)
	}
	return s.Load(matches[0])
}
func Directory(dir string, dev bool) (Package, error) {
	files := map[string][]byte{}
	for _, name := range []string{"offload-extension.yaml", "plugin.wasm", "LICENSE", "README.md"} {
		path := filepath.Join(dir, name)
		st, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !st.Mode().IsRegular() || st.Size() > sizeLimit {
			return Package{}, fmt.Errorf("invalid file %s", path)
		}
		files[name], e = os.ReadFile(path)
		if e != nil {
			return Package{}, e
		}
	}
	return Parse(files, dev)
}
func Pack(p Package) ([]byte, error) {
	if len(p.Files["LICENSE"]) == 0 {
		return nil, errors.New("missing LICENSE")
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	hashes := map[string]string{}
	var names []string
	for name, v := range p.Files {
		hashes[name] = model.Hash(v)
		names = append(names, name)
	}
	sort.Strings(names)
	for _, n := range append(names, "checksums.json") {
		w, e := z.Create(n)
		if e != nil {
			return nil, e
		}
		v := p.Files[n]
		if n == "checksums.json" {
			v = model.JSON(hashes)
		}
		if _, e = w.Write(v); e != nil {
			return nil, e
		}
	}
	if e := z.Close(); e != nil {
		return nil, e
	}
	_, e := Unpack(b.Bytes())
	return b.Bytes(), e
}
func Unpack(b []byte) (Package, error) {
	if len(b) > sizeLimit {
		return Package{}, errors.New("package too large")
	}
	z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if e != nil {
		return Package{}, e
	}
	files := map[string][]byte{}
	left := int64(sizeLimit)
	for _, f := range z.File {
		switch f.Name {
		case "offload-extension.yaml", "plugin.wasm", "LICENSE", "README.md", "checksums.json":
		default:
			return Package{}, fmt.Errorf("unexpected package member %q", f.Name)
		}
		if _, ok := files[f.Name]; ok || !f.Mode().IsRegular() {
			return Package{}, errors.New("duplicate or non-regular member")
		}
		r, e := f.Open()
		if e != nil {
			return Package{}, e
		}
		v, e := io.ReadAll(io.LimitReader(r, left+1))
		r.Close()
		left -= int64(len(v))
		if e != nil || left < 0 {
			return Package{}, errors.New("invalid or oversized package")
		}
		files[f.Name] = v
	}
	var hashes map[string]string
	if e = json.Unmarshal(files["checksums.json"], &hashes); e != nil {
		return Package{}, e
	}
	delete(files, "checksums.json")
	if len(hashes) != len(files) || len(files["LICENSE"]) == 0 {
		return Package{}, errors.New("incomplete package")
	}
	for n, v := range files {
		if hashes[n] != model.Hash(v) {
			return Package{}, errors.New("invalid checksum " + n)
		}
	}
	return Parse(files, false)
}
func Keygen(dest string) error {
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return e
	}
	f, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if _, e = f.WriteString(hex.EncodeToString(priv)); e != nil {
		return e
	}
	return os.WriteFile(dest+".pub", []byte(hex.EncodeToString(pub)), 0644)
}
func Sign(key, file string) error {
	raw, e := os.ReadFile(key)
	if e != nil {
		return e
	}
	k, e := hex.DecodeString(strings.TrimSpace(string(raw)))
	if e != nil || len(k) != ed25519.PrivateKeySize {
		return errors.New("bad signing key")
	}
	b, e := os.ReadFile(file)
	if e != nil {
		return e
	}
	return os.WriteFile(file+".sig", []byte(hex.EncodeToString(ed25519.Sign(k, b))), 0644)
}
func verify(pub, sig string, b []byte) bool {
	k, _ := hex.DecodeString(strings.TrimSpace(pub))
	s, _ := hex.DecodeString(strings.TrimSpace(sig))
	return len(k) == ed25519.PublicKeySize && ed25519.Verify(k, b, s)
}
func load(source string) ([]byte, error) { return loadContext(context.Background(), source) }
func loadContext(ctx context.Context, source string) ([]byte, error) {
	var r io.ReadCloser
	if strings.HasPrefix(source, "https://") {
		client := http.Client{Timeout: 45 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 6 {
				return errors.New("unsafe redirect")
			}
			return nil
		}}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if e != nil {
			return nil, e
		}
		res, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		r = res.Body
		if res.StatusCode != 200 {
			r.Close()
			return nil, fmt.Errorf("download: %s", res.Status)
		}
	} else {
		if strings.Contains(source, "://") {
			return nil, errors.New("expected HTTPS")
		}
		f, e := os.Open(source)
		if e != nil {
			return nil, e
		}
		r = f
	}
	defer r.Close()
	b, e := io.ReadAll(io.LimitReader(r, sizeLimit+1))
	if len(b) > sizeLimit {
		return nil, errors.New("download too large")
	}
	return b, e
}
func (s Store) Catalog() (Releases, error) { return s.CatalogContext(context.Background()) }
func (s Store) CatalogContext(ctx context.Context) (Releases, error) {
	src, key := s.Index, s.Key
	if src == "" {
		src = IndexURL
	}
	if key == "" {
		key = IndexKey
	}
	if src == "" {
		return nil, errors.New("no signed index configured, use a direct package or configure index")
	}
	b, e := loadContext(ctx, src)
	if e != nil {
		return nil, e
	}
	sig, e := loadContext(ctx, src+".sig")
	if e != nil {
		return nil, e
	}
	if !verify(key, string(sig), b) {
		return nil, errors.New("invalid index signature")
	}
	var entries Releases
	if e = json.Unmarshal(b, &entries); e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, it := range entries {
		k := it.Name + "@" + it.Version
		if !model.Name.MatchString(it.Name) || seen[k] || len(it.SHA256) != 64 {
			return nil, errors.New("invalid index record")
		}
		if _, e = semver.StrictNewVersion(it.Version); e != nil {
			return nil, e
		}
		seen[k] = true
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return semver.MustParse(entries[i].Version).GreaterThan(semver.MustParse(entries[j].Version))
	})
	return entries, nil
}
func (s Store) Install(source string, dev bool, expected string) error {
	return s.install(source, dev, expected, nil)
}

func (s Store) install(source string, dev bool, expected string, restore *Record) error {
	var p Package
	var b []byte
	var e error
	rec := Record{Source: source, Dev: dev}
	if dev {
		rec.Path, e = filepath.Abs(source)
		if e != nil {
			return e
		}
		p, e = Directory(rec.Path, true)
	} else {
		var item Entry
		target := source
		switch {
		case strings.HasPrefix(source, "github:"):
			repo := strings.Split(strings.TrimPrefix(source, "github:"), "/")
			if len(repo) != 2 || !model.Name.MatchString(repo[0]) || !model.Name.MatchString(repo[1]) {
				return errors.New("use github:owner/repository")
			}
			target = "https://github.com/" + strings.Join(repo, "/") + "/releases/latest/download/extension.offload"
			if restore != nil {
				if _, err := semver.StrictNewVersion(restore.Version); err != nil {
					return err
				}
				target = "https://github.com/" + strings.Join(repo, "/") + "/releases/download/v" + restore.Version + "/extension.offload"
			}
		case strings.HasPrefix(source, "https://"):
		case strings.HasSuffix(source, ".offload"):
			target, e = filepath.Abs(source)
			if e != nil {
				return e
			}
			rec.Source = target
		default:
			name, ver, pinned := strings.Cut(source, "@")
			if pinned && ver == "" {
				return errors.New("expected NAME@VERSION")
			}
			entries, e := s.Catalog()
			if e != nil {
				return e
			}
			for _, x := range entries {
				if x.Name == name && (ver == "" || ver == x.Version) {
					item = x
					break
				}
			}
			if item.ID == "" {
				return errors.New("package not in index")
			}
			target = item.URL
			if !strings.HasPrefix(target, "https://") && (s.Index == "" || strings.HasPrefix(s.Index, "https://") || !filepath.IsAbs(target)) {
				return errors.New("index must use HTTPS")
			}
		}
		b, e = load(target)
		if e != nil && restore == nil && strings.HasPrefix(source, "github:") {
			// During a beta GitHub may have no stable "latest" release.
			repo := strings.TrimPrefix(source, "github:")
			data, err := load("https://api.github.com/repos/" + repo + "/releases?per_page=10")
			var releases []struct {
				Assets []struct {
					URL string `json:"browser_download_url"`
				}
			}
			if err == nil && json.Unmarshal(data, &releases) == nil {
			search:
				for _, release := range releases {
					for _, asset := range release.Assets {
						if strings.HasPrefix(asset.URL, "https://github.com/"+repo+"/releases/download/") && strings.HasSuffix(asset.URL, "/extension.offload") {
							b, e = load(asset.URL)
							break search
						}
					}
				}
			}
		}
		if e != nil {
			return e
		}
		rec.Digest = model.Hash(b)
		if restore != nil && rec.Digest != restore.Digest {
			return errors.New("previous release checksum changed, rollback aborted")
		}
		if item.ID != "" && (rec.Digest != item.SHA256 || !verify(item.Key, item.Signature, b)) {
			return errors.New("invalid publisher signature or checksum")
		}
		p, e = Unpack(b)
		if e == nil && item.ID != "" && (p.Metadata.ID != item.ID || item.Version != p.Metadata.Version || item.Name != filepath.Base(item.ID)) {
			return errors.New("manifest/index mismatch")
		}
		rec.Path = filepath.Join(s.Dir, "packages", rec.Digest+".offload")
	}
	if e != nil {
		return e
	}
	name := filepath.Base(p.Metadata.ID)
	if expected != "" && name != expected {
		return errors.New("update changed extension name")
	}
	old, err := s.Get(name)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if old.Path != "" {
		if installed, err := s.Load(name); err == nil && installed.Metadata.ID != p.Metadata.ID {
			return errors.New("name belongs to a different extension")
		}
	}
	// Verify even a same-version download before declaring it current.
	if expected != "" && restore == nil && old.FromCatalog(name) && !newer(p.Metadata.Version, old.Version) {
		return s.change(name, old, nil)
	}
	rec.Permissions = p.Permissions
	rec.Version = p.Metadata.Version
	for _, env := range appendEnv(p.Manifest) {
		rec.Images = append(rec.Images, env.Image)
	}
	prompt := fmt.Sprintf("%s@%s from %q\nSHA256 %s\nPermissions %s\nImages %q\nInstall?", p.Metadata.ID, rec.Version, source, rec.Digest, model.JSON(rec.Permissions), rec.Images)
	if s.InstallPrompt != nil {
		prompt = s.InstallPrompt(p.Metadata.ID, rec)
	}
	if restore != nil {
		prompt = "Rollback " + name + " to " + restore.Version + "?\n" + prompt
	}
	if !s.Approve(prompt) {
		return errors.New("installation declined")
	}
	return s.change(name, old, func() error {
		if !dev {
			if err := workspace.Atomic(rec.Path, b); err != nil {
				return err
			}
		}
		// Keep only a receipt. Reinstalling the same package should not
		// discard the last distinct version available for rollback.
		if old.Path != "" && (old.Path != rec.Path || old.Digest != rec.Digest) {
			if err := workspace.Atomic(s.file(name)+".previous", model.JSON(old)); err != nil {
				return err
			}
		}
		return workspace.Atomic(s.file(name), model.JSON(rec))
	})
}

func (s Store) Manage(op, name string) error {
	r, e := s.Get(name)
	if e != nil {
		return e
	}
	switch op {
	case "update":
		source := r.Source
		if r.FromCatalog(name) {
			source = name
		}
		return s.Install(source, r.Dev, name)
	case "remove":
		return s.change(name, r, func() error {
			if err := os.Remove(s.file(name) + ".previous"); err != nil && !os.IsNotExist(err) {
				return err
			}
			return os.Remove(s.file(name))
		})
	case "rollback":
		b, err := os.ReadFile(s.file(name) + ".previous")
		if os.IsNotExist(err) {
			return fmt.Errorf("no previous version for %s", name)
		}
		if err != nil {
			return err
		}
		var prev Record
		if err = json.Unmarshal(b, &prev); err != nil {
			return err
		}
		source := prev.Source
		if prev.Dev {
			source = prev.Path
		} else if prev.FromCatalog(name) {
			source = name + "@" + prev.Version
		}
		if err = s.install(source, prev.Dev, name, &prev); err != nil {
			return fmt.Errorf("cannot restore %s@%s: %w", name, prev.Version, err)
		}
		return nil
	}
	return errors.New("unknown operation")
}
