package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/ui"
	"offload.dev/offload/internal/workspace"
)

type toolChoice struct {
	id                     string
	provider               toolchain.Provider
	spec                   extensions.ToolchainSpec
	localSDK               toolchain.Identity
	preferred              *toolchain.Identity
	decision               string
	host                   toolchain.Identity
	selected               toolchain.Identity
	base, selector, digest string
}

func localToolchain(project, id string, spec extensions.ToolchainSpec) (*toolChoice, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	base := filepath.Join(home, ".cache", "offload", "toolchains")
	// Preserve the original GCC selector path used by native build hooks.
	if id != "gcc" {
		base = filepath.Join(base, id)
	}
	c := &toolChoice{id: id, provider: toolchain.Lookup(id), spec: spec, base: base, selector: filepath.Join(base, "selected", model.Hash([]byte(project)))}
	c.host, err = c.provider.Local("")
	if err != nil {
		return nil, err
	}
	c.selected = c.host
	b, _ := os.ReadFile(c.selector)
	if !spec.RequireHostVersion && spec.RequireMatch && spec.Archive != "" && string(b) == spec.Archive {
		if identity, e := c.provider.Local(filepath.Join(base, spec.Archive)); e == nil {
			c.localSDK = identity
			c.digest = spec.Archive
		}
	}
	return c, nil
}

func (c *toolChoice) install(renderer *ui.Renderer, s *session, want toolchain.Identity, digest string) error {
	if !toolchain.Digest.MatchString(digest) {
		return errors.New("no pinned compiler archive for this worker")
	}
	if err := os.MkdirAll(c.base, 0700); err != nil {
		return err
	}
	dest := filepath.Join(c.base, digest)
	if _, err := os.Stat(dest); err == nil {
		identity, err := c.provider.Local(dest)
		if err != nil || identity != want {
			return fmt.Errorf("cached compiler in %s does not match worker "+c.provider.Name()+" %s", dest, want.Version)
		}
		return nil
	}
	renderer.Phase("Preparing pinned "+c.provider.Name()+" "+want.Version+" archive on worker", 0)
	if err := s.Send(model.Request{Op: c.id + "-archive", Sysroot: c.spec.Sysroot}); err != nil {
		return err
	}
	var ev model.Event
	if err := s.Read(&ev); err != nil {
		return err
	}
	if ev.Kind == "error" {
		return errors.New(ev.Text)
	}
	if ev.Kind != c.id+"-archive" || len(ev.Files) != 1 || ev.Files[0].Path != c.id+".tar.gz" || ev.Files[0].Size > 512<<20 || ev.Files[0].Hash != digest {
		return errors.New("worker " + c.provider.Name() + " archive does not match the extension's pinned digest")
	}
	stage, err := os.MkdirTemp(c.base, ".sdk-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	// Receive verifies the pinned SHA-256 before extraction or execution.
	s.Progress = renderer.Phase("Downloading and verifying "+c.provider.Name()+" "+want.Version+" · "+ui.ByteSize(ev.Files[0].Size), ev.Files[0].Size)
	defer func() { s.Progress = nil }()
	if err = s.Receive(root, ev.Files, false); err != nil {
		return err
	}
	renderer.Phase("Unpacking and testing "+c.provider.Name()+" "+want.Version+" locally", 0)
	sdk := stage + "/sdk"
	if err = c.provider.PrepareLocal(stage, want); err != nil {
		return err
	}
	if actual, e := c.provider.Local(sdk); e != nil || actual != want {
		return errors.New("prepared toolchain does not match worker")
	}
	if err = os.Rename(sdk, dest); err != nil {
		if other, e := c.provider.Local(dest); e != nil || other != want {
			return err
		}
	}
	return nil
}

func (o *options) negotiateToolchain(s *session, req *model.Request, c *toolChoice, spec *extensions.ToolchainSpec) error {
	var caps struct{ Toolchains []string }
	if json.Unmarshal(s.hello.Data, &caps) != nil || !slices.Contains(caps.Toolchains, c.id) {
		return fmt.Errorf("worker does not support %s, update the Offload server", c.provider.Name())
	}
	defer o.ui.Stop()
	offer := model.Request{Op: "negotiate-toolchain", Provider: c.id, CompilerProgress: true, Compiler: &c.host}
	offer.ChooseCompiler = !spec.MustMatch()
	offer.RequireHostVersion = spec.RequireHostVersion
	if _, pinned := spec.ImageArchives[req.Plan.Environment.Image]; pinned {
		// Probe the image itself. A substitute mounted on PATH may not
		// provide the versioned executable the integration invokes.
		// The strict host equality check below still applies.
		offer.Compiler = nil
		offer.RequireHostVersion = false
		o.ui.Phase("Checking pinned "+c.provider.Name()+" in worker image", 0)
	} else if spec.RequireHostVersion {
		o.ui.Phase("Requiring local "+c.provider.Name()+" "+c.host.Version+" on worker (no fallback)", 0)
	} else {
		offer.PreferredCompiler = c.preferred
		o.ui.Phase("Checking worker for "+c.provider.Name()+" "+c.host.Version+" ("+c.host.Target+")", 0)
	}
	offer.Plan.Environment.Image = req.Plan.Environment.Image
	offer.Plan.Network = req.Plan.Network
	if err := s.Send(offer); err != nil {
		return err
	}
	expected := c.preferred
	var ev model.Event
	for {
		ev = model.Event{}
		if err := s.Read(&ev); err != nil {
			return err
		}
		if ev.Kind == c.id+"-options" {
			var menu model.CompilerMenu
			if spec.MustMatch() || json.Unmarshal(ev.Data, &menu) != nil || (menu.Download && req.Plan.Network != "bridge") {
				return errors.New("invalid worker compiler menu")
			}
			choice, err := o.chooseCompiler(menu, c.host, c.provider.Name())
			if err != nil {
				return err
			}
			expected = &choice
			if err = s.Send(model.Request{Op: c.id + "-select", Compiler: &choice}); err != nil {
				return err
			}
			o.ui.Phase("Checking selected "+c.provider.Name()+" "+choice.Version, 0)
			continue
		}
		if ev.Kind != "progress" {
			break
		}
		o.ui.Phase(ev.Text, 0)
	}
	if ev.Kind == "error" {
		return errors.New(ev.Text)
	}
	var worker toolchain.Identity
	if (ev.Kind != c.id+"-match" && ev.Kind != c.id+"-offer") || json.Unmarshal(ev.Data, &worker) != nil || !worker.Valid() {
		return errors.New("invalid worker " + c.provider.Name() + " selection")
	}
	if spec.RequireHostVersion && worker != c.host {
		return fmt.Errorf("worker must match local %s %s, target %s and fingerprint, received %s. No fallback allowed", c.provider.Name(), c.host.Version, c.host.Target, worker.Version)
	}
	if !spec.MustMatch() && worker != c.host && (expected == nil || *expected != worker) {
		return errors.New("worker returned an unselected compiler")
	}
	selected := "native"
	if spec.RequireMatch && c.host != worker {
		if worker.Target != c.host.Target {
			return fmt.Errorf("incompatible "+c.provider.Name()+" targets: client %s, worker %s", c.host.Target, worker.Target)
		}
		selected = spec.Archive
		if c.localSDK != worker || c.digest != selected {
			if err := c.install(o.ui, s, worker, selected); err != nil {
				return fmt.Errorf("no compatible "+c.provider.Name()+" (client %s, worker %s): %w", c.host.Version, worker.Version, err)
			}
		}
	}
	if err := workspace.Atomic(c.selector, []byte(selected)); err != nil {
		return err
	}
	if c.decision != "" {
		if err := workspace.Atomic(c.decision, model.JSON(worker)); err != nil {
			return err
		}
	}
	c.selected = worker
	if req.Toolchains == nil {
		req.Toolchains = map[string]toolchain.Identity{}
	}
	req.Toolchains[c.id] = worker
	o.ui.Stop()
	message := fmt.Sprintf(c.provider.Name()+" %s · %s · client and worker match", worker.Version, worker.Target)
	if !spec.RequireMatch && c.host != worker {
		message = fmt.Sprintf("Worker "+c.provider.Name()+" %s · local "+c.provider.Name()+" %s · local compilation may be required", worker.Version, c.host.Version)
	} else if selected != "native" {
		message += fmt.Sprintf(" (cached SDK, host "+c.provider.Name()+" %s)", c.host.Version)
	}
	o.ui.Event(model.Event{Kind: "toolchain", Text: message})
	return nil
}

// A decision belongs to one checkout and worker. Source edits and elapsed
// time do not invalidate it. Never use a saved identity as an executable path.
func (o *options) loadDecision(c *toolChoice, req model.Request, spec *extensions.ToolchainSpec) {
	key := model.Key(o.server, o.Servers[o.server], req.Workspace, req.Plan.Extension, req.Plan.Environment.Image, req.Plan.Network, string(model.JSON(c.host)), string(model.JSON(spec)))
	if c.id != "gcc" {
		key = model.Key(c.id, key)
	}
	c.decision = filepath.Join(o.dir, "compiler-choices", key+".json")
	c.preferred = nil
	c.selected = c.host
	if o.reselectCompiler || spec.RequireHostVersion {
		return
	}
	b, err := os.ReadFile(c.decision)
	var g toolchain.Identity
	if err != nil || json.Unmarshal(b, &g) != nil || !g.Valid() || g.Target != c.host.Target || g == c.host {
		return
	}
	if spec.RequireMatch && (c.digest == "" || g != c.localSDK) {
		return
	}
	c.preferred = &g
	c.selected = g
}

func (o *options) chooseCompiler(menu model.CompilerMenu, host toolchain.Identity, name string) (toolchain.Identity, error) {
	o.ui.Stop()
	var labels []string
	var choices []toolchain.Identity
	add := func(g toolchain.Identity, label string) {
		if g.Valid() && g.Target == host.Target {
			labels = append(labels, label)
			choices = append(choices, g)
		}
	}
	if menu.Download {
		add(host, "Download matching "+name+" "+host.Version+" on worker (slower once, preserves local compatibility)")
	}
	for _, g := range menu.Cached {
		if g != host && g.Valid() {
			add(g, "Use cached "+name+" "+g.Version+" ("+g.Fingerprint[:8]+")")
		}
	}
	if menu.Image != nil && *menu.Image != host {
		add(*menu.Image, "Use worker image "+name+" "+menu.Image.Version)
	}
	if len(labels) == 0 {
		return host, errors.New("worker has no compatible compiler choices")
	}
	if o.ui.NonInteractive {
		if menu.Download {
			return host, nil
		}
		return host, errors.New("no exact compiler available, run interactively to select an alternative")
	}
	title := "No exact match for " + name + " " + host.Version + ". Offload will remember your choice. Other compilers may require a local rebuild. Use --reselect-compiler to choose again."
	var answer string
	if o.ui.JSON {
		o.ui.Event(model.Event{Kind: "compiler-choice", Text: title, Data: model.JSON(labels)})
		for {
			line, err := o.stdinReader().ReadString('\n')
			if err != nil && len(line) == 0 {
				return host, errors.New("compiler selection cancelled")
			}
			var ev model.Event
			if json.Unmarshal([]byte(line), &ev) != nil || ev.Kind != "compiler-choice" {
				continue
			}
			answer = ev.Text
			break
		}
	} else {
		fmt.Fprintln(os.Stderr, title)
		for i, label := range labels {
			fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, label)
		}
		fmt.Fprint(os.Stderr, "Select a compiler by number, or press Enter to cancel: ")
		answer, _ = o.stdinReader().ReadString('\n')
	}
	index, err := strconv.Atoi(strings.TrimSpace(answer))
	if err != nil || index < 1 || index > len(choices) {
		return host, errors.New("compiler selection cancelled")
	}
	return choices[index-1], nil
}

// Inspect once per invocation. Action policies come from the approved package
// and are independent of cached or live worker capabilities.
func (o *options) inspectTools(project string, r extensions.Requirements) ([]*toolChoice, error) {
	var tools []*toolChoice
	for _, id := range r.Providers() {
		o.ui.Phase("Checking local "+toolchain.Lookup(id).Name(), 0)
		policy := r.Toolchains[id]
		policy.RequireHostVersion = policy.RequireHostVersion || o.requireHostVersion
		choice, err := localToolchain(project, id, policy)
		o.ui.Stop()
		if err != nil {
			return nil, err
		}
		tools = append(tools, choice)
	}
	return tools, nil
}

// Replay saved identities for local freshness. Negotiate again on a live miss.
func (o *options) resolveTools(s *session, req *model.Request, tools []*toolChoice) error {
	if len(tools) == 0 {
		return nil
	}
	req.Toolchains = make(map[string]toolchain.Identity, len(tools))
	for _, choice := range tools {
		o.loadDecision(choice, *req, &choice.spec)
		if s == nil {
			req.Toolchains[choice.id] = choice.selected
			continue
		}
		if err := o.negotiateToolchain(s, req, choice, &choice.spec); err != nil {
			return err
		}
	}
	return nil
}
