// Package extensions evaluates untrusted, independently distributed action definitions.
package extensions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Masterminds/semver/v3"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"go.yaml.in/yaml/v3"
	"io"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/toolchain"
	"offload.dev/offload/internal/workspace"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Metadata struct {
	ID                                  string `json:"id"`
	Name, Version, Description, License string
}
type Permissions struct {
	ProjectRead   []string `yaml:"projectRead" json:"projectRead"`
	RemoteNetwork bool     `yaml:"remoteNetwork" json:"remoteNetwork"`
	ArtifactWrite []string `yaml:"artifactWrite" json:"artifactWrite"`
}
type Input struct {
	Type    string   `json:"type"`
	Default string   `json:"default"`
	Choices []string `json:"choices,omitempty"`
}

type ToolchainSpec struct {
	Sysroot            bool `yaml:"sysroot" json:"sysroot,omitempty"`
	RequireHostVersion bool `yaml:"requireHostVersion" json:"requireHostVersion,omitempty"`
	RequireMatch       bool `yaml:"requireMatch" json:"requireMatch,omitempty"`
	Archive            string
	ImageArchives      map[string]string `yaml:"imageArchives,omitempty" json:"imageArchives,omitempty"`
	Actions            []string
}

// Exact host matching is stronger than agreement on a shared fallback.
func (p ToolchainSpec) MustMatch() bool { return p.RequireMatch || p.RequireHostVersion }

// Integration is static package content, never supplied by a worker or WASM.
type Integration struct {
	Toolchains map[string]ToolchainSpec `json:",omitempty"`
	GCC        *ToolchainSpec           `json:",omitempty"` // Legacy integration.gcc, normalized during parsing.
	Script     string
	Append     map[string]string
	Defaults   map[string]string
	Cache      string
}

type Action struct {
	Fresh     []string
	Clean     []string
	Steps     []model.Step     `json:"steps"`
	Artifacts []model.Artifact `json:"artifacts"`
}
type Manifest struct {
	Requires      map[string]string
	Integration   *Integration
	API           string `yaml:"apiVersion"`
	Kind          string
	Metadata      Metadata
	Compatibility struct{ Core string }
	Detect        struct{ Files []string }
	Environment   model.Environment
	Environments  map[string]model.Environment
	Inputs        map[string]Input
	Caches        []model.Cache
	Resources     model.Resources
	Permissions   Permissions
	Sync          struct{ Exclude []string }
	Actions       map[string]Action
	Hooks         []string
	Plugin        string
}
type Package struct {
	Manifest
	Files map[string][]byte
}

var pinned = regexp.MustCompile("(^|@)sha256:[0-9a-f]{64}$")

func Parse(files map[string][]byte, dev bool) (Package, error) {
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(files["offload-extension.yaml"]))
	dec.KnownFields(true)
	if e := dec.Decode(&m); e != nil {
		return Package{}, e
	}
	ids := strings.Split(m.Metadata.ID, "/")
	if m.API != model.API || m.Kind != "Extension" || len(ids) != 2 || !model.Name.MatchString(ids[0]) || !model.Name.MatchString(ids[1]) || len(m.Actions) == 0 {
		return Package{}, fmt.Errorf("invalid manifest API, kind, id or actions")
	}
	if _, e := semver.StrictNewVersion(m.Metadata.Version); e != nil {
		return Package{}, e
	}
	if v, e := semver.NewConstraint(m.Compatibility.Core); e != nil || !v.Check(semver.MustParse(model.CompatibilityVersion)) {
		return Package{}, fmt.Errorf("incompatible core %q", m.Compatibility.Core)
	}
	if m.Plugin != "" && (m.Plugin != "plugin.wasm" || len(files[m.Plugin]) == 0) {
		return Package{}, fmt.Errorf("missing plugin.wasm")
	}
	for _, p := range append(append([]string{}, m.Permissions.ProjectRead...), m.Detect.Files...) {
		if !model.Safe(p) || workspace.Sensitive(p) {
			return Package{}, fmt.Errorf("unsafe project read %q", p)
		}
	}
	for _, p := range m.Permissions.ArtifactWrite {
		if !model.Safe(strings.TrimSuffix(p, "/")) || workspace.Sensitive(p) {
			return Package{}, fmt.Errorf("unsafe output grant")
		}
	}
	for _, env := range appendEnv(m) {
		if !model.Image.MatchString(env.Image) || !dev && !pinned.MatchString(env.Image) {
			return Package{}, fmt.Errorf("pin image %q by sha256 digest", env.Image)
		}
		for id, v := range env.Provides {
			if _, err := semver.NewVersion(v); err != nil || !dependencyName.MatchString(id) {
				return Package{}, fmt.Errorf("invalid environment capability %q", id)
			}
		}
	}
	if _, err := m.environment("", nil, nil); err != nil {
		return Package{}, err
	}
	if len(m.Permissions.ProjectRead) > 32 {
		return Package{}, fmt.Errorf("metadata read limit exceeded")
	}
	for _, h := range m.Hooks {
		switch h {
		case "detect", "resolve", "plan", "inputs", "artifacts", "diagnostics":
		default:
			return Package{}, fmt.Errorf("unknown hook %q", h)
		}
	}
	if spec := m.Integration; spec != nil {
		if spec.GCC != nil {
			if spec.Toolchains == nil {
				spec.Toolchains = map[string]ToolchainSpec{}
			}
			if _, exists := spec.Toolchains["gcc"]; exists {
				return Package{}, fmt.Errorf("duplicate GCC policy")
			}
			spec.Toolchains["gcc"] = *spec.GCC
			spec.GCC = nil
		}
		for id, g := range spec.Toolchains {
			if toolchain.Lookup(id) == nil {
				return Package{}, fmt.Errorf("unknown toolchain provider %q", id)
			}
			if g.Sysroot && (g.Archive == "" || !g.RequireMatch) || len(g.Actions) == 0 || g.Archive != "" && !toolchain.Digest.MatchString(g.Archive) {
				return Package{}, fmt.Errorf("invalid %s negotiation settings", id)
			}
			for image, digest := range g.ImageArchives {
				declared := false
				for _, candidate := range appendEnv(m) {
					if candidate.Image == image {
						declared = true
						break
					}
				}
				if !declared || !toolchain.Digest.MatchString(digest) || !g.RequireMatch {
					return Package{}, fmt.Errorf("invalid %s image archive for %q", id, image)
				}
			}
			for _, a := range g.Actions {
				if _, ok := m.Actions[a]; !ok {
					return Package{}, fmt.Errorf("unknown %s action %q", id, a)
				}
			}
		}
		if len(files["integration"]) == 0 {
			return Package{}, fmt.Errorf("missing integration")
		}
		paths := []string{spec.Script}
		if spec.Cache != "" {
			if strings.ContainsAny(spec.Cache, "!*?[]#") {
				return Package{}, fmt.Errorf("cache requires a literal directory")
			}
			paths = append(paths, spec.Cache)
		}
		for path, line := range spec.Append {
			if strings.TrimSpace(line) == "" || strings.ContainsAny(line, "\r\n\x00") {
				return Package{}, fmt.Errorf("invalid integration line")
			}
			paths = append(paths, path)
		}
		for path, line := range spec.Defaults {
			if k, _, ok := strings.Cut(line, "="); !ok || strings.TrimSpace(k) == "" || strings.ContainsAny(line, "\r\n\x00") {
				return Package{}, fmt.Errorf("invalid default")
			}
			paths = append(paths, path)
		}
		seen := map[string]bool{}
		for _, path := range paths {
			if seen[path] || !model.Safe(path) || workspace.Sensitive(path) {
				return Package{}, fmt.Errorf("unsafe or duplicate integration path %q", path)
			}
			seen[path] = true
		}
	}
	for name, a := range m.Actions {
		for _, path := range a.Fresh {
			if !model.Safe(path) || workspace.Sensitive(path) || m.check(Action{Artifacts: []model.Artifact{{To: path}}}) != nil {
				return Package{}, fmt.Errorf("invalid freshness output %q", path)
			}
		}
		for _, action := range a.Clean {
			if len(m.Actions[action].Fresh) == 0 {
				return Package{}, fmt.Errorf("unknown clean target %q", action)
			}
		}
		if m.Plugin == "" {
			plan := model.Plan{API: model.API, Environment: m.Environment, Steps: a.Steps, Caches: m.Caches, Artifacts: a.Artifacts}
			if e := plan.Validate(); e != nil {
				return Package{}, e
			}
		}
		if !model.Name.MatchString(name) {
			return Package{}, fmt.Errorf("invalid action")
		}
		if e := m.check(a); e != nil {
			return Package{}, e
		}
	}
	return Package{m, files}, nil
}
func appendEnv(m Manifest) []model.Environment {
	x := []model.Environment{m.Environment}
	for _, v := range m.Environments {
		x = append(x, v)
	}
	return x
}
func (m Manifest) check(a Action) error {
	for _, art := range a.Artifacts {
		ok := false
		for _, p := range m.Permissions.ArtifactWrite {
			p = strings.TrimSuffix(p, "/")
			if art.To == p || strings.HasPrefix(art.To, p+"/") {
				ok = true
			}
		}
		if !ok {
			return fmt.Errorf("artifact %q outside granted destinations", art.To)
		}
	}
	return nil
}

type Context struct {
	Requirements *Requirements     `json:"requirements,omitempty"`
	Hook         string            `json:"hook"`
	Action       string            `json:"action"`
	Files        map[string]string `json:"files"`
	Inputs       map[string]string `json:"inputs"`
	Server       json.RawMessage   `json:"server,omitempty"`
	Diagnostic   string            `json:"diagnostic,omitempty"`
}
type Result struct {
	Requires    map[string]string `json:"requires,omitempty"`
	Native      map[string]string `json:"native,omitempty"`
	Error       string            `json:"error"`
	Match       *bool             `json:"match"`
	Environment string            `json:"environment"`
	Steps       []model.Step      `json:"steps"`
	Artifacts   []model.Artifact  `json:"artifacts"`
	Exclude     []string          `json:"exclude"`
	Diagnostic  string            `json:"diagnostic"`
}
type limited struct{ bytes.Buffer }

func (w *limited) Write(p []byte) (int, error) {
	if w.Len()+len(p) > 1<<20 {
		return 0, fmt.Errorf("extension response too large")
	}
	return w.Buffer.Write(p)
}
func (p Package) HasHook(h string) bool {
	if p.Plugin == "" {
		return false
	}
	if len(p.Hooks) == 0 {
		return h == "detect" || h == "plan"
	}
	for _, v := range p.Hooks {
		if h == v {
			return true
		}
	}
	return false
}
func (p Package) Diagnostic(text string) string {
	if !p.HasHook("diagnostics") {
		return text
	}
	v, e := p.call(Context{Hook: "diagnostics", Diagnostic: text})
	if e == nil && v.Diagnostic != "" {
		return v.Diagnostic
	}
	return text
}
func (p Package) call(c Context) (Result, error) {
	var v Result
	if !p.HasHook(c.Hook) {
		return v, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(1024).WithCloseOnContextDone(true))
	defer r.Close(ctx)
	if _, e := wasi_snapshot_preview1.Instantiate(ctx, r); e != nil {
		return v, e
	}
	var out limited
	config := wazero.NewModuleConfig().WithStdin(bytes.NewReader(model.JSON(c))).WithStdout(&out)
	if _, e := r.InstantiateWithConfig(ctx, p.Files[p.Plugin], config); e != nil {
		return v, fmt.Errorf("sandbox: %w", e)
	}
	if e := json.Unmarshal(out.Bytes(), &v); e != nil {
		return v, fmt.Errorf("invalid plugin result: %w", e)
	}
	if v.Error != "" {
		return v, fmt.Errorf("%s", v.Error)
	}
	return v, nil
}
func (p Package) context(root *os.Root, action string, inputs map[string]string) (Context, error) {
	c := Context{Action: action, Files: map[string]string{}, Inputs: map[string]string{}}
	for k := range inputs {
		if _, ok := p.Inputs[k]; !ok {
			return c, fmt.Errorf("unknown input %q", k)
		}
	}
	for k, v := range p.Inputs {
		value, ok := inputs[k]
		if !ok {
			value = v.Default
		}
		var e error
		switch v.Type {
		case "integer":
			_, e = strconv.Atoi(value)
		case "boolean":
			_, e = strconv.ParseBool(value)
		case "string":
		default:
			e = fmt.Errorf("unknown type %q", v.Type)
		}
		if e != nil {
			return c, e
		}
		if len(v.Choices) > 0 {
			allowed := false
			for _, x := range v.Choices {
				if value == x {
					allowed = true
				}
			}
			if !allowed {
				return c, fmt.Errorf("invalid choice %s", k)
			}
		}
		c.Inputs[k] = value
	}
	for _, name := range p.Permissions.ProjectRead {
		for d := filepath.Dir(name); d != "."; d = filepath.Dir(d) {
			if st, err := root.Lstat(d); err == nil && !st.IsDir() {
				return c, fmt.Errorf("metadata path contains symlink")
			}
		}
		i, e := root.Lstat(name)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return c, e
		}
		if !i.Mode().IsRegular() || i.Size() > 1<<20 {
			return c, fmt.Errorf("expected small regular file %s", name)
		}
		f, e := root.Open(name)
		if e != nil {
			return c, e
		}
		b, e := io.ReadAll(io.LimitReader(f, 1<<20))
		f.Close()
		if e != nil {
			return c, e
		}
		c.Files[name] = string(b)
	}
	return c, nil
}
func (p Package) Matches(root *os.Root) (bool, error) {
	if len(p.Detect.Files) == 0 && p.Plugin == "" {
		return false, nil
	}
	for _, name := range p.Detect.Files {
		if i, e := root.Lstat(name); e != nil || !i.Mode().IsRegular() {
			return false, nil
		}
	}
	if p.Plugin == "" {
		return true, nil
	}
	c, e := p.context(root, "", nil)
	if e != nil {
		return false, e
	}
	c.Hook = "detect"
	v, e := p.call(c)
	return v.Match == nil || *v.Match, e
}
func (p Package) Plan(root *os.Root, action string, inputs map[string]string, server json.RawMessage) (model.Plan, []string, error) {
	plan, exclude, _, err := p.Discover(root, action, inputs, server)
	return plan, exclude, err
}

func (p Package) Discover(root *os.Root, action string, inputs map[string]string, server json.RawMessage) (model.Plan, []string, Requirements, error) {
	var plan model.Plan
	a, ok := p.Actions[action]
	if !ok {
		return plan, nil, Requirements{}, fmt.Errorf("unknown action %q", action)
	}
	c, e := p.context(root, action, inputs)
	if e != nil {
		return plan, nil, Requirements{}, e
	}
	c.Server = server
	var v Result
	for _, hook := range []string{"resolve", "inputs", "plan", "artifacts"} {
		c.Hook = hook
		res, err := p.call(c)
		if err != nil {
			return plan, nil, Requirements{}, err
		}
		if hook == "resolve" {
			requirements, err := p.requirements(action, res.Native)
			if err != nil {
				return plan, nil, Requirements{}, err
			}
			requirements.Runtime = res.Requires
			c.Requirements = &requirements
		}
		if res.Environment != "" {
			v.Environment = res.Environment
		}
		if res.Steps != nil {
			v.Steps = res.Steps
		}
		if res.Artifacts != nil {
			v.Artifacts = res.Artifacts
		}
		v.Exclude = append(v.Exclude, res.Exclude...)
	}
	env, err := p.environment(v.Environment, server, c.Requirements.Runtime)
	if err != nil {
		return plan, nil, Requirements{}, err
	}
	for id, policy := range c.Requirements.Toolchains {
		if digest, ok := policy.ImageArchives[env.Image]; ok {
			policy.Archive = digest
			c.Requirements.Toolchains[id] = policy
		}
	}
	if v.Steps != nil {
		a.Steps = v.Steps
	}
	if v.Artifacts != nil {
		a.Artifacts = v.Artifacts
	}
	if e = p.check(a); e != nil {
		return plan, nil, Requirements{}, e
	}
	plan = model.Plan{API: model.API, Extension: p.Metadata.ID, Environment: env, Steps: a.Steps, Artifacts: a.Artifacts, Caches: p.Caches, Resources: p.Resources, Network: "none"}
	if p.Permissions.RemoteNetwork {
		plan.Network = "bridge"
	}
	// Copy the plan so evaluating a second action cannot inherit substitutions.
	var cp model.Plan
	_ = json.Unmarshal(model.JSON(plan), &cp)
	if err := resolveCacheKeys(cp.Caches, c.Requirements.Native); err != nil {
		return plan, nil, Requirements{}, err
	}
	for i, s := range cp.Steps {
		for j, arg := range s.Argv {
			arg = strings.ReplaceAll(arg, "{{workspace}}", "/workspace")
			for k, x := range c.Inputs {
				arg = strings.ReplaceAll(arg, "{{inputs."+k+"}}", x)
			}
			if strings.Contains(arg, "{{inputs.") {
				return plan, nil, Requirements{}, fmt.Errorf("unknown placeholder %q", arg)
			}
			cp.Steps[i].Argv[j] = arg
		}
	}
	return cp, append(slices.Clone(p.Sync.Exclude), v.Exclude...), *c.Requirements, cp.Validate()
}

func resolveCacheKeys(caches []model.Cache, native map[string]string) error {
	for i, cache := range caches {
		if strings.HasPrefix(cache.Key, "{{native.") {
			id := strings.TrimSuffix(strings.TrimPrefix(cache.Key, "{{native."), "}}")
			version, ok := native[id]
			if !ok || version == "" || cache.Key != "{{native."+id+"}}" {
				return fmt.Errorf("cache %q requires native dependency %q", cache.ID, id)
			}
			caches[i].Key = model.Key(id, version)
		}
	}
	return nil
}
