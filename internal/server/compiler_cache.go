package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"path/filepath"
	"strings"
	"time"

	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
)

// Keep each version in the ordinary cache tree. The same directory mtime
// drives idle expiry and LRU cleanup for build caches and compilers.
func touchCompiler(dir string) error {
	now := time.Now()
	return os.Chtimes(dir, now, now)
}

func (s *Server) compilerDir(key string) string { return filepath.Join(s.base, "cache", key) }

// Serialize cold fills and give each negotiation a lease. Once the job is
// accepted the existing busy-workspace guard also protects its mounted SDK.
func (s workerTool) acquireCompiler(ctx context.Context, image string, want toolchain.Identity, network bool, progress func(string)) (string, error) {
	if !want.Valid() {
		return "", fmt.Errorf("invalid %s identity", s.provider.Name())
	}
	key := s.compilerKey(image, want)
	dir := s.compilerDir(key)
	progress("Checking shared worker cache for " + s.provider.Name() + " " + want.Version)
	if !s.compilerMu.TryLock() {
		progress("Waiting for another compiler cache operation")
		s.compilerMu.Lock()
	}
	defer s.compilerMu.Unlock()
	if _, err := os.Stat(dir); err == nil {
		progress("Testing cached " + s.provider.Name() + " " + want.Version + " and checking fingerprint")
		actual, e := s.provider.ProbeCached(ctx, image, dir+"/sdk")
		if e != nil || actual != want {
			return "", fmt.Errorf("cached "+s.provider.Name()+" no longer matches %s", want.Version)
		}
		return key, nil
	}
	if !network {
		return "", fmt.Errorf("%s %s is not cached and acquisition requires network access", s.provider.Name(), want.Version)
	}
	stage, err := os.MkdirTemp(s.base, ".compiler-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = os.Mkdir(stage+"/sdk", 0755); err != nil {
		return "", err
	}
	progress(s.provider.Name() + " " + want.Version + " missing from worker cache · checking package repositories (may take several minutes)")
	if err = s.provider.Fetch(ctx, image, stage+"/sdk", want, progress); err == nil {
		progress("Testing downloaded " + s.provider.Name() + " " + want.Version + " and checking fingerprint")
		var actual toolchain.Identity
		actual, err = s.provider.ProbeCached(ctx, image, stage+"/sdk")
		if err == nil && actual != want {
			err = fmt.Errorf("available "+s.provider.Name()+" %s or fingerprint differs", actual.Version)
		}
	}
	if err != nil {
		return "", fmt.Errorf("cannot provision "+s.provider.Name()+" %s from image repositories: %w", want.Version, err)
	}
	if err = os.WriteFile(stage+"/identity.json", model.JSON(want), 0600); err != nil {
		return "", err
	}
	if err = s.publishCompiler(stage, dir); err != nil {
		return "", err
	}

	return key, nil
}

func (s *Server) publishCompiler(stage, dir string) error {
	var size int64
	if err := filepath.Walk(stage, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		size += info.Size()
		return nil
	}); err != nil {
		return err
	}
	if size > int64(s.limits.Budget)<<30 {
		return fmt.Errorf("toolchain exceeds server storage budget")
	}
	return os.Rename(stage, dir)
}

func (s workerTool) compilerKey(image string, g toolchain.Identity) string {
	return s.id + "-" + g.Version + "-" + model.Key(image, string(model.JSON(g)))
}

// Only advertise SDKs belonging to this pinned image and target. The cache
// key authenticates the association and the selected SDK is probed again.
func (s workerTool) cachedCompilers(ctx context.Context, image string, want toolchain.Identity) []toolchain.Identity {
	dirs, _ := os.ReadDir(filepath.Join(s.base, "cache"))
	var result []toolchain.Identity
	for _, d := range dirs {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), s.id+"-") || strings.HasPrefix(d.Name(), s.id+"-export-") {
			continue
		}
		dir := s.compilerDir(d.Name())
		var g toolchain.Identity
		b, err := os.ReadFile(dir + "/identity.json")
		if os.IsNotExist(err) {
			// Older SDKs have no identity sidecar. Recover it once, only if the
			// original image-specific key matches the offline probe.
			g, err = s.provider.ProbeCached(ctx, image, dir+"/sdk")
			if err != nil || !g.Valid() || s.compilerKey(image, g) != d.Name() {
				continue
			}
			_ = os.WriteFile(dir+"/identity.json", model.JSON(g), 0600)
		} else if err != nil || json.Unmarshal(b, &g) != nil {
			continue
		}
		if g.Valid() && g.Target == want.Target && g != want && s.compilerKey(image, g) == d.Name() {
			result = append(result, g)
		}
	}
	return result
}
