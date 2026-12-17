package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/bmatcuk/doublestar/v4"
	ignore "github.com/sabhiram/go-gitignore"
	"io"
	"io/fs"
	"offload.dev/offload/internal/model"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func Sensitive(p string) bool {
	for _, part := range strings.Split(strings.ToLower(p), "/") {
		switch part {
		case ".git", ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config", ".offload", ".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials.json", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", "offload.yaml":
			return true
		}
		if part == ".env" || strings.HasPrefix(part, ".env.") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".p12") {
			return true
		}
	}
	return false
}
func Digest(r *os.Root, p string) (string, error) {
	f, e := r.Open(p)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	_, e = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), e
}

type record struct {
	Size, Mtime, Ctime, Inode int64
	Hash                      string
}

func Scan(r *os.Root, excludes []string, localCache string) ([]model.File, error) {
	old := map[string]record{}
	b, _ := os.ReadFile(localCache)
	_ = json.Unmarshal(b, &old)
	next := map[string]record{}
	rules := map[string]*ignore.GitIgnore{}
	var files []model.File
	e := fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if p != "." {
			// A killed client may leave an uncommitted artifact staging tree.
			skip := Sensitive(p) || strings.HasPrefix(p, ".offload-download-") || strings.HasPrefix(p, ".offload-edit-")
			s := p
			if d.IsDir() {
				s += "/"
			}
			for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
				if ig := rules[dir]; ig != nil && ig.MatchesPath(strings.TrimPrefix(s, dir+"/")) {
					skip = true
				}
				if dir == "." {
					break
				}
			}
			if skip {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			var lines []string
			for _, name := range []string{".gitignore", ".offloadignore"} {
				q := filepath.Join(p, name)
				if i, e := r.Lstat(q); e == nil && i.Mode().IsRegular() && i.Size() < 1<<20 {
					if b, e := r.ReadFile(q); e == nil {
						lines = append(lines, strings.Split(string(b), "\n")...)
					}
				}
			}
			if p == "." {
				lines = append(lines, excludes...)
			}
			if len(lines) > 0 {
				rules[p] = ignore.CompileIgnoreLines(lines...)
			}
			return nil
		}
		i, e := d.Info()
		if e != nil {
			return e
		}
		f := model.File{Path: p, Size: i.Size(), Mode: i.Mode().Perm()}
		switch {
		case i.Mode()&fs.ModeSymlink != 0:
			f.Link, e = r.Readlink(p)
			if e != nil {
				return e
			}
			f.Hash = model.Hash([]byte(f.Link))
			if _, e = r.Stat(p); e != nil {
				return fmt.Errorf("unresolved or escaping symlink %q: %w", p, e)
			}
		case i.Mode().IsRegular():
			st := i.Sys().(*syscall.Stat_t)
			k := record{Size: i.Size(), Mtime: i.ModTime().UnixNano(), Ctime: st.Ctim.Nano(), Inode: int64(st.Ino)}
			v := old[p]
			hash := v.Hash
			v.Hash = ""
			if k != v || hash == "" {
				hash, e = Digest(r, p)
				if e != nil {
					return e
				}
			}
			f.Hash = hash
			k.Hash = hash
			next[p] = k
		default:
			return nil
		}
		if !f.Valid() {
			return fmt.Errorf("unsafe path or link %s", p)
		}
		files = append(files, f)
		return nil
	})
	if e == nil && localCache != "" {
		_ = Atomic(localCache, model.JSON(next))
	}
	return files, e
}
func Atomic(p string, b []byte) error {
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), p)
}

// A completed manifest alone authorizes deleting a formerly managed input.
// A partial apply is replayed from verified blobs before any worker starts.
func Apply(base string, files []model.File) error {
	r, e := os.OpenRoot(base + "/src")
	if e != nil {
		return e
	}
	defer r.Close()
	next := map[string]model.File{}
	for _, f := range files {
		if !f.Valid() {
			return fmt.Errorf("invalid input")
		}
		next[f.Path] = f
	}
	for _, n := range []string{"/manifest", "/pending"} {
		var old []model.File
		b, e := os.ReadFile(base + n)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if e = json.Unmarshal(b, &old); e != nil {
			return e
		}
		for _, f := range old {
			if _, ok := next[f.Path]; !ok && f.Valid() {
				if e = r.Remove(f.Path); e != nil && !os.IsNotExist(e) {
					return e
				}
				for d := filepath.Dir(f.Path); d != "."; d = filepath.Dir(d) {
					if r.Remove(d) != nil {
						break
					}
				}
			}
		}
	}
	if e = Atomic(base+"/pending", model.JSON(files)); e != nil {
		return e
	}
	for _, f := range files {
		if e = r.MkdirAll(filepath.Dir(f.Path), 0755); e != nil {
			return e
		}
		if i, err := r.Lstat(f.Path); err == nil {
			if i.Mode().IsRegular() && i.Size() == f.Size && i.Mode().Perm() == f.Mode && f.Link == "" {
				if h, err := Digest(r, f.Path); err == nil && h == f.Hash {
					continue
				}
			}
			if e = r.Remove(f.Path); e != nil {
				return e
			}
		}
		if f.Link != "" {
			e = r.Symlink(f.Link, f.Path)
		} else {
			e = Copy(base+"/blobs/"+f.Hash, r, f.Path, f.Mode)
		}
		if e != nil {
			return e
		}
	}
	return os.Rename(base+"/pending", base+"/manifest")
}
func Copy(src string, r *os.Root, p string, mode fs.FileMode) error {
	in, e := os.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := r.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer out.Close()
	if _, e = io.Copy(out, in); e != nil {
		return e
	}
	return out.Chmod(mode)
}

// Collect snapshots approved regular files. It never follows worker symlinks.
func Collect(src, dst string, patterns []model.Artifact) ([]model.File, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	r, e := os.OpenRoot(src)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	if e = os.MkdirAll(dst, 0700); e != nil {
		return nil, e
	}
	out, e := os.OpenRoot(dst)
	if e != nil {
		return nil, e
	}
	defer out.Close()
	var files []model.File
	e = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.Type().IsRegular() {
			return nil
		}
		for _, a := range patterns {
			ok, _ := doublestar.Match(a.From, p)
			if !ok {
				continue
			}
			dest := a.To
			if strings.HasSuffix(dest, "/") {
				prefix, _ := doublestar.SplitPattern(a.From)
				dest += strings.TrimPrefix(p, strings.TrimSuffix(prefix, "/")+"/")
			}
			if !model.Safe(dest) || Sensitive(dest) {
				return fmt.Errorf("unsafe destination %q", dest)
			}
			i, e := d.Info()
			if e != nil {
				return e
			}
			if e = out.MkdirAll(filepath.Dir(dest), 0700); e != nil {
				return e
			}
			if e = Copy(filepath.Join(src, p), out, dest, i.Mode().Perm()); e != nil {
				return e
			}
			h, e := Digest(out, dest)
			if e != nil {
				return e
			}
			files = append(files, model.File{Path: dest, Mode: i.Mode().Perm(), Size: i.Size(), Hash: h})
			break
		}
		return nil
	})
	return files, e
}
