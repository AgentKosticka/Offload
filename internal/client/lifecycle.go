package client

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/workspace"
)

func clientNamespace(home string) (string, error) {
	path := home + "/client-id"
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		id := rand.Text()
		if err = workspace.Atomic(path, []byte(id)); err != nil {
			return "", err
		}
		return id, nil
	}
	if err != nil {
		return "", err
	}
	if !model.Name.Match(b) {
		return "", fmt.Errorf("invalid client-id")
	}
	return string(b), nil
}

// Only static, explicitly approved package data can edit project configuration.
// Install the script first so an interruption never leaves a dangling apply line.
func (o *options) integrate(root *os.Root, pkg extensions.Package) error {
	spec := pkg.Integration
	key := o.grantPath(root, pkg.Metadata.ID)
	grant, err := loadGrant(key, pkg)
	if err != nil {
		return err
	}
	script := pkg.Files["integration"]
	digest := model.Hash(script)
	type edit struct {
		path string
		data []byte
		mode os.FileMode
	}
	var edits []edit
	var summary strings.Builder
	check := func(path, line string, defaults bool) error {
		for d := filepath.Dir(path); d != "."; d = filepath.Dir(d) {
			if st, e := root.Lstat(d); e == nil && !st.IsDir() {
				return fmt.Errorf("unsafe integration directory %s", d)
			}
		}
		mode := os.FileMode(0644)
		var old []byte
		if st, e := root.Lstat(path); e == nil {
			if !st.Mode().IsRegular() || st.Size() > 1<<20 {
				return fmt.Errorf("invalid integration file %s", path)
			}
			mode = st.Mode().Perm()
			old, e = root.ReadFile(path)
			if e != nil {
				return e
			}
		} else if !os.IsNotExist(e) || (!defaults && path != spec.Script) {
			return e
		}
		data := script
		if path == spec.Script {
			if string(old) == string(script) {
				return nil
			}
			if old != nil && model.Hash(old) != strings.Split(grant.Stamp, "\n")[0] {
				return fmt.Errorf("refusing to replace modified %s", path)
			}
			fmt.Fprintf(&summary, "Install %s from the extension package (SHA256 %s)\n", path, digest)
		} else {
			name, _, _ := strings.Cut(line, "=")
			for _, existing := range strings.Split(string(old), "\n") {
				if strings.TrimSpace(existing) == line {
					return nil
				}
				if defaults {
					fields := strings.FieldsFunc(existing, func(r rune) bool { return strings.ContainsRune("=:\t ", r) })
					if len(fields) > 0 && fields[0] == name {
						return nil
					}
				}
			}
			fmt.Fprintf(&summary, "Append to %s: %s\n", path, line)
			data = append(old, []byte("\n"+line+"\n")...)
		}
		grant.Changes[path] = managedChange{Line: line, Created: old == nil, Hash: model.Hash(data), Default: defaults}
		edits = append(edits, edit{path, data, mode})
		return nil
	}
	if e := check(spec.Script, "", false); e != nil {
		return e
	}
	for p, line := range spec.Append {
		if e := check(p, line, false); e != nil {
			return e
		}
	}
	for p, line := range spec.Defaults {
		if e := check(p, line, true); e != nil {
			return e
		}
	}
	stamp := digest + "\n" + model.Hash(model.JSON(spec))
	if len(edits) == 0 && grant.Stamp == stamp {
		return nil
	}
	if spec.Cache != "" {
		fmt.Fprintf(&summary, "Share native cache entries in %s with the worker\n", spec.Cache)
	}
	for _, id := range slices.Sorted(maps.Keys(spec.Toolchains)) {
		policy := spec.Toolchains[id]
		name := toolchain.Lookup(id).Name()
		if policy.RequireHostVersion || o.requireHostVersion {
			fmt.Fprintf(&summary, "Require the worker to use the local %s version, target and fingerprint. Stop before upload if unavailable. No fallback.\n", name)
		} else if policy.RequireMatch {
			fmt.Fprintf(&summary, "Require matching %s, target and fingerprint. Automatically try the worker cache and permitted downloads.\n", name)
			for _, image := range slices.Sorted(maps.Keys(policy.ImageArchives)) {
				fmt.Fprintf(&summary, "Use the pinned %s SDK for %s (SHA256 %s).\n", name, image, policy.ImageArchives[image])
			}
			if policy.Archive != "" {
				fmt.Fprintf(&summary, "If needed, download and run the extension-pinned %s in Offload’s private cache (SHA256 %s). System tools stay unchanged.\n", name, policy.Archive)
			}
		} else {
			fmt.Fprintf(&summary, "Choose %s on a worker cache miss. A different toolchain can limit local build reuse.\n", name)
		}
	}
	review := fmt.Sprintf(`Enable %s build reuse for this project?

Your usual build commands can reuse compatible worker outputs, and the worker can reuse local builds. This avoids compiling the same code twice.

Usually you approve once per checkout on this computer. Offload asks again if the integration changes or setup needs repair.

Revoke later with offload permissions revoke %s or choose Offload: Manage Permissions in VS Code.

Project: %s
Local builds will run %s. Approve only if you trust this extension and worker.

%s
Cancel stops this build without applying these changes. Run the build again to review later.`, pkg.Metadata.ID, strings.Split(pkg.Metadata.ID, "/")[1], root.Name(), spec.Script, summary.String())
	if !o.approve(review) {
		return fmt.Errorf("build cancelled before integration setup")
	}
	for _, edit := range edits {
		if e := root.MkdirAll(filepath.Dir(edit.path), 0755); e != nil {
			return e
		}
		if e := replaceProjectFile(root, edit.path, edit.data, edit.mode); e != nil {
			return e
		}
	}
	grant.Stamp = stamp
	grant.Script = spec.Script
	grant.ExistingHook = false
	for path := range spec.Append {
		if _, owned := grant.Changes[path]; !owned {
			grant.ExistingHook = true
		}
	}
	grant.Cache = spec.Cache
	grant.Legacy = false
	return workspace.Atomic(key, model.JSON(grant))
}

func replaceProjectFile(root *os.Root, path string, data []byte, mode os.FileMode) error {
	tmp := ".offload-edit-" + rand.Text()
	f, e := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if e != nil {
		return e
	}
	_, e = f.Write(data)
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e == nil {
		e = root.Rename(tmp, path)
	}
	if e != nil {
		root.Remove(tmp)
		return e
	}
	return nil
}

var cacheEntry = regexp.MustCompile("^([a-f0-9]{32}|[a-f0-9]{64}|[a-f0-9]{4}[0-9a-v]{29})$")

// Native cache files are optional seeds, never source inputs to freshness.
func seeds(root *os.Root, dir string, outputs []model.File) ([]model.File, error) {
	for d := dir; d != "."; d = filepath.Dir(d) {
		if st, err := root.Lstat(d); err == nil && !st.IsDir() {
			return nil, fmt.Errorf("unsafe cache directory %s", d)
		}
	}
	cache, e := root.OpenRoot(dir)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer cache.Close()
	entries, e := fs.ReadDir(cache.FS(), ".")
	if e != nil {
		return nil, e
	}
	downloaded := map[string]bool{}
	for _, f := range outputs {
		downloaded[f.Hash] = true
	}
	var files []model.File
	for _, entry := range entries {
		if !cacheEntry.MatchString(entry.Name()) {
			continue
		}
		st, e := cache.Lstat(entry.Name())
		if e != nil || !st.Mode().IsRegular() {
			continue
		}
		hash, e := workspace.Digest(cache, entry.Name())
		if e != nil {
			return nil, e
		}
		if !downloaded[hash] {
			files = append(files, model.File{Path: dir + "/" + entry.Name(), Size: st.Size(), Mode: st.Mode().Perm(), Hash: hash})
		}
	}
	return files, nil
}

type receipt struct {
	Caps  json.RawMessage
	Key   string
	Files []model.File
}

func readReceipt(path string) receipt {
	var r receipt
	b, _ := os.ReadFile(path)
	if json.Unmarshal(b, &r) != nil {
		return receipt{}
	}
	return r
}
func matches(root *os.Root, f model.File) bool {
	if !f.Valid() || workspace.Sensitive(f.Path) {
		return false
	}
	for d := filepath.Dir(f.Path); d != "."; d = filepath.Dir(d) {
		if st, e := root.Lstat(d); e != nil || !st.IsDir() {
			return false
		}
	}
	st, e := root.Lstat(f.Path)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != f.Mode || st.Size() != f.Size {
		return false
	}
	hash, e := workspace.Digest(root, f.Path)
	return e == nil && hash == f.Hash
}
func (r receipt) fresh(root *os.Root, key string, required []string) bool {
	if r.Key != key || len(required) == 0 {
		return false
	}
	found := map[string]bool{}
	for _, f := range r.Files {
		if !matches(root, f) {
			return false
		}
		found[f.Path] = f.Size > 0
	}
	for _, p := range required {
		if !found[p] {
			return false
		}
	}
	return true
}
func (r receipt) publish(root *os.Root, path string, next receipt, home string) error {
	// A pre-existing identical file can satisfy a delta without ever becoming ours.
	var owned map[string]string
	b, _ := os.ReadFile(home + "/downloads/" + model.Key(root.Name()))
	if json.Unmarshal(b, &owned) != nil {
		owned = nil
	}
	keep := map[string]bool{}
	for _, f := range next.Files {
		keep[f.Path] = true
	}
	for _, f := range r.Files {
		if !keep[f.Path] && owned[f.Path] == f.Hash && matches(root, f) {
			if e := root.Remove(f.Path); e != nil {
				return e
			}
		}
	}
	return workspace.Atomic(path, model.JSON(next))
}
