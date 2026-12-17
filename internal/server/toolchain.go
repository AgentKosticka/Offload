package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"

	"regexp"
	"slices"
	"time"

	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/wire"
	"offload.dev/offload/internal/workspace"
)

type workerTool struct {
	*Server
	id       string
	provider toolchain.Provider
}

func (s *Server) providerIDs() []string { return slices.Sorted(maps.Keys(s.providers)) }

var pinnedImage = regexp.MustCompile(`(^|@)sha256:[a-f0-9]{64}$`)

func (s workerTool) sendSDK(ctx context.Context, c *wire.Conn, image string, sysroot bool) error {
	export := s.provider.Export
	key := model.Key(image)
	if sysroot {
		p, ok := s.provider.(toolchain.SysrootExporter)
		if !ok {
			return errors.New("provider does not export a linker sysroot")
		}
		export = p.ExportSysroot
		key = model.Key(image, "sysroot-v2")
	}
	name := s.id + ".tar.gz"
	dir := s.compilerDir(s.id + "-export-" + key)
	err := func() error {
		s.compilerMu.Lock()
		defer s.compilerMu.Unlock()
		if _, err := os.Stat(dir + "/" + name); err == nil {
			return nil
		}
		stage, err := os.MkdirTemp(s.base, ".compiler-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		file, err := os.Create(stage + "/" + name)
		if err != nil {
			return err
		}
		err = export(ctx, image, file)
		closeErr := file.Close()
		if err != nil {
			return fmt.Errorf("cannot export worker "+s.provider.Name()+": %w", err)
		}
		if closeErr != nil {
			return closeErr
		}
		return s.publishCompiler(stage, dir)
	}()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Stat(name)
	if err != nil {
		return err
	}
	hash, err := workspace.Digest(root, name)
	if err != nil {
		return err
	}
	files := []model.File{{Path: name, Hash: hash, Size: st.Size(), Mode: 0600}}
	if err = c.Send(model.Event{Kind: s.id + "-archive", Files: files}); err != nil {
		return err
	}
	if err = c.Upload(root, files); err != nil {
		return err
	}
	return touchCompiler(dir)
}

// Negotiation and dispatch share a connection. No job ID, workspace lock or
// project transfer exists until both ends have confirmed the same compiler.
func (s *Server) negotiateToolchains(c *wire.Conn, offer model.Request) error {
	image := offer.Plan.Environment.Image
	if !model.Image.MatchString(image) || !pinnedImage.MatchString(image) {
		return errors.New("toolchain negotiation requires a digest-pinned image")
	}
	legacy := offer.Op == "negotiate-gcc"
	if legacy {
		offer.Provider = "gcc"
	}
	selected := map[string]toolchain.Identity{}
	caches := map[string]string{}
	timeout := 5 * time.Minute
	if offer.Plan.Network == "bridge" {
		// A cold fill can require both a full repository index and compiler packages.
		timeout = 20 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	s.mu.Lock()
	s.negotiating++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.negotiating--
		s.mu.Unlock()
	}()
	for {
		id := offer.Provider
		provider := s.providers[id]
		if _, duplicate := selected[id]; duplicate || provider == nil || offer.Plan.Environment.Image != image {
			return errors.New("invalid or duplicate toolchain provider or changed image")
		}
		tool := workerTool{s, id, provider}
		progress := func(text string) {
			if offer.CompilerProgress {
				if err := c.Send(model.Event{Kind: "progress", Text: text}); err != nil {
					cancel()
				}
			}
		}
		identity, cache, err := tool.selectCompiler(ctx, c, offer, progress)
		if err != nil {
			return err
		}
		selected[id] = identity
		if cache != "" {
			caches[id] = cache
		}
		kind := id + "-offer"
		if offer.Compiler != nil && *offer.Compiler == identity {
			kind = id + "-match"
		}
		if err = c.Send(model.Event{Kind: kind, Data: model.JSON(identity)}); err != nil {
			return err
		}
		var req model.Request
		if err = c.Read(&req); err != nil {
			return err
		}
		if req.Op == id+"-archive" && cache == "" {
			if err = tool.sendSDK(ctx, c, image, req.Sysroot); err != nil {
				return err
			}
			req = model.Request{}
			if err = c.Read(&req); err != nil {
				return err
			}
		}
		if !legacy && req.Op == "negotiate-toolchain" {
			offer = req
			continue
		}
		if legacy && req.Compiler != nil {
			req.Toolchains = map[string]toolchain.Identity{"gcc": *req.Compiler}
			req.Compiler = nil
		}
		if req.Op != "run" || req.Plan.Environment.Image != image || req.Compiler != nil || !maps.Equal(req.Toolchains, selected) {
			return errors.New("worker image or toolchain selection changed before dispatch")
		}
		req.Plan.ToolchainCaches = caches
		return s.submit(c, req)
	}
}

func (s workerTool) selectCompiler(ctx context.Context, c *wire.Conn, offer model.Request, progress func(string)) (toolchain.Identity, string, error) {
	image := offer.Plan.Environment.Image
	native, probeErr := s.provider.Native(ctx, image)
	if offer.RequireHostVersion && offer.Compiler == nil {
		return native, "", errors.New("missing required host toolchain")
	}
	if offer.Compiler == nil {
		return native, "", probeErr
	}
	want := *offer.Compiler
	if !want.Valid() {
		return native, "", errors.New("invalid requested compiler")
	}
	if probeErr == nil {
		if native == want {
			return native, "", nil
		}
		if native.Target != want.Target {
			return native, "", errors.New("incompatible " + s.provider.Name() + " targets")
		}
		progress("Worker image has " + s.provider.Name() + " " + native.Version + " with a different toolchain fingerprint")
	}
	network := offer.Plan.Network == "bridge"
	// Never start a download while checking a remembered choice or before
	// the user has selected an option. Prefer an exact hit, even on a new fill.
	if offer.RequireHostVersion {
		key, err := s.acquireCompiler(ctx, image, want, network, progress)
		if err != nil {
			return native, "", fmt.Errorf("worker requires local %s %s (%s) and matching fingerprint. No fallback allowed. Use a matching worker image or repository. %w", s.provider.Name(), want.Version, want.Target, err)
		}
		return want, key, nil
	}
	interactive := offer.ChooseCompiler
	preferred := offer.PreferredCompiler
	auto := !interactive && preferred == nil
	cache, err := s.acquireCompiler(ctx, image, want, network && auto, progress)
	if err == nil {
		return want, cache, nil
	}
	if preferred != nil && preferred.Valid() && preferred.Target == want.Target {
		if probeErr == nil && *preferred == native {
			progress("Reusing saved worker image " + s.provider.Name() + " " + native.Version)
			return native, "", nil
		}
		if interactive {
			if key, e := s.acquireCompiler(ctx, image, *preferred, false, progress); e == nil {
				return *preferred, key, nil
			}
		}
	}
	if !interactive {
		if !auto && network {
			cache, err = s.acquireCompiler(ctx, image, want, true, progress)
			if err == nil {
				return want, cache, nil
			}
		}
		if probeErr != nil {
			return native, "", fmt.Errorf("%w (requested "+s.provider.Name()+" unavailable: %v)", probeErr, err)
		}
		progress("No matching worker SDK for " + s.provider.Name() + " " + want.Version + " · checking pinned " + s.provider.Name() + " " + native.Version + " fallback")
		return native, "", nil
	}
	menu := model.CompilerMenu{Download: network, Cached: s.cachedCompilers(ctx, image, want)}
	if probeErr == nil {
		menu.Image = &native
	}
	for {
		if !menu.Download && menu.Image == nil && len(menu.Cached) == 0 {
			return native, "", err
		}
		if err = c.Send(model.Event{Kind: s.id + "-options", Data: model.JSON(menu)}); err != nil {
			return native, "", err
		}
		var choice model.Request
		if err = c.Read(&choice); err != nil {
			return native, "", err
		}
		if choice.Op != s.id+"-select" || choice.Compiler == nil {
			return native, "", errors.New("missing compiler choice")
		}
		selected := *choice.Compiler
		switch {
		case selected == want && menu.Download:
			cache, err = s.acquireCompiler(ctx, image, want, true, progress)
			if err == nil {
				return want, cache, nil
			}
			menu.Download = false
			progress("Could not provision " + s.provider.Name() + " " + want.Version + " with a matching fingerprint. Choose an installed compiler or cancel.")
		case menu.Image != nil && selected == native:
			return native, "", nil
		case slices.Contains(menu.Cached, selected):
			cache, err = s.acquireCompiler(ctx, image, selected, false, progress)
			return selected, cache, err
		default:
			return native, "", errors.New("compiler was not offered")
		}
	}
}
