// Package model is the language-independent execution contract.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/bmatcuk/doublestar/v4"
	"io/fs"
	"offload.dev/offload/internal/toolchain"
	"path"
	"regexp"
	"strings"
	"time"
)

const Version = "1.0.0-beta.5"
const CompatibilityVersion = "1.0.0"
const API = "offload.dev/v1"
const Protocol = 1

var Name = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,80}$")
var Image = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._:/@-]{0,350}$")
var EnvKey = regexp.MustCompile("^[a-zA-Z_][a-zA-Z_0-9]*$")

func Hash(b []byte) string       { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func Key(parts ...string) string { return Hash([]byte(strings.Join(parts, "\x00")))[:32] }
func JSON(x any) []byte {
	b, e := json.Marshal(x)
	if e != nil {
		panic(e)
	}
	return b
}
func Safe(s string) bool { return fs.ValidPath(s) && s != "." && !strings.ContainsAny(s, "\x00\\\r\n") }

type Step struct {
	Name         string   `json:"name,omitempty"`
	Argv         []string `json:"argv"`
	Dir          string   `json:"dir,omitempty"`
	AllowFailure bool     `json:"allowFailure,omitempty" yaml:"allowFailure"`
}
type Cache struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Key  string `json:"key,omitempty"`
}
type Artifact struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type Resources struct {
	CPUs    int    `json:"cpus"`
	Memory  string `json:"memory"`
	Timeout string `json:"timeout"`
}
type Environment struct {
	Arch     string            `json:"arch,omitempty"`
	Provides map[string]string `json:"provides,omitempty"`
	Image    string            `json:"image"`
	Env      map[string]string `json:"env,omitempty"`
}
type Plan struct {
	// Assigned only by the server after a successful compiler handshake.
	ToolchainCaches map[string]string `json:"-" yaml:"-"`
	API             string            `json:"apiVersion" yaml:"apiVersion"`
	Extension       string            `json:"extension,omitempty"`
	Environment     Environment       `json:"environment"`
	Steps           []Step            `json:"steps"`
	Resources       Resources         `json:"resources"`
	Network         string            `json:"network"`
	Caches          []Cache           `json:"caches,omitempty"`
	Artifacts       []Artifact        `json:"artifacts,omitempty"`
}

func (p Plan) Validate() error {
	if p.API != API || !Image.MatchString(p.Environment.Image) || len(p.Steps) == 0 || len(p.Steps) > 128 {
		return fmt.Errorf("invalid API, image or step count")
	}
	if p.Network != "" && p.Network != "none" && p.Network != "bridge" {
		return fmt.Errorf("invalid network")
	}
	for k := range p.Environment.Env {
		if !EnvKey.MatchString(k) {
			return fmt.Errorf("invalid env key")
		}
	}
	for _, s := range p.Steps {
		if len(s.Argv) == 0 || s.Argv[0] == "" || s.Dir != "" && !Safe(s.Dir) {
			return fmt.Errorf("invalid step %q", s.Name)
		}
	}
	for _, a := range p.Artifacts {
		if !Safe(a.From) || !doublestar.ValidatePattern(a.From) || !Safe(strings.TrimSuffix(a.To, "/")) {
			return fmt.Errorf("unsafe artifact %q -> %q", a.From, a.To)
		}
	}
	for _, c := range p.Caches {
		if !Name.MatchString(c.ID) || path.Dir(c.Path) != "/cache" || !Name.MatchString(path.Base(c.Path)) || path.Clean(c.Path) != c.Path {
			return fmt.Errorf("invalid cache %q", c.Path)
		}
	}
	return nil
}

type File struct {
	Path string
	Hash string
	Size int64
	Mode fs.FileMode
	Link string `json:",omitempty"`
}

func (f File) Valid() bool {
	if !Safe(f.Path) || f.Size < 0 || f.Mode > 0777 {
		return false
	}
	if f.Link != "" {
		return !path.IsAbs(f.Link) && Safe(path.Join(path.Dir(f.Path), f.Link)) && f.Hash == Hash([]byte(f.Link))
	}
	b, e := hex.DecodeString(f.Hash)
	return e == nil && len(b) == 32
}

type CompilerMenu struct {
	Download bool
	Image    *toolchain.Identity
	Cached   []toolchain.Identity
}

type Request struct {
	Sysroot            bool                          `json:",omitempty"`
	RequireHostVersion bool                          `json:",omitempty"`
	Provider           string                        `json:",omitempty"`
	Toolchains         map[string]toolchain.Identity `json:",omitempty"`
	ChooseCompiler     bool                          `json:",omitempty"`
	PreferredCompiler  *toolchain.Identity           `json:",omitempty"`
	CompilerProgress   bool                          `json:",omitempty"`
	Compiler           *toolchain.Identity           `json:",omitempty"`
	Op                 string
	ID, Workspace      string
	Plan               Plan
	Files              []File
	PTY                bool   `json:",omitempty"`
	Stdin              bool   `json:",omitempty"`
	Term               string `json:",omitempty"`
	Rows, Cols         uint16 `json:",omitempty"`
}
type Job struct {
	ID, Workspace, State string
	Created              time.Time
	Exit                 int
	Error                string `json:",omitempty"`
}
type Event struct {
	Kind  string          `json:"kind"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Files []File          `json:"files,omitempty"`
	Code  int             `json:"code,omitempty"`
	Bytes []byte          `json:"bytes,omitempty"`
	Rows  uint16          `json:"rows,omitempty"`
	Cols  uint16          `json:"cols,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}
