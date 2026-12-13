package extensions

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"offload.dev/offload/internal/model"
)

// Serialize the brief local commit and cleanup, never downloads or prompts.
// Recheck the record in case another CLI changed it during approval.
func (s Store) change(name string, old Record, commit func() error) error {
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return err
	}
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	current, err := s.Get(name)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if !bytes.Equal(model.JSON(current), model.JSON(old)) {
		return errors.New("extension changed during operation, retry")
	}
	if commit != nil {
		if err = commit(); err != nil {
			// A failed record write can leave a newly staged archive. The
			// active digest is still protected by the on-disk record.
			return errors.Join(err, s.prune(name, old))
		}
	}
	if err = s.prune(name, old); err != nil {
		return fmt.Errorf("extension change saved, package cleanup failed: %w", err)
	}
	return nil
}

// Remove only obsolete, content-addressed Offload archives of this extension.
// Never unlink an arbitrary path from a record, a user-supplied source, or a
// development directory. This also cleans up archives left by older clients.
func (s Store) prune(name string, old Record) error {
	dir := filepath.Join(s.Dir, "packages")
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected a package directory")
	}
	keep := map[string]bool{}
	// Protect the live record even when enumeration is unavailable.
	if r, err := s.Get(name); err == nil {
		keep[r.Digest] = true
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, n := range s.List() {
		if r, err := s.Get(n); err == nil {
			keep[r.Digest] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		digest, ok := strings.CutSuffix(entry.Name(), ".offload")
		if !ok || len(digest) != 64 || keep[digest] || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if path == old.Source || !info.Mode().IsRegular() || info.Size() > sizeLimit {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if model.Hash(data) != digest {
			continue
		}
		p, err := Unpack(data)
		if err != nil || filepath.Base(p.Metadata.ID) != name {
			continue
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}
