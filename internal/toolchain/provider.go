// Package toolchain owns the trusted providers used by both ends of a build.
// Manifests select built-ins by ID and cannot supply executable probes.
package toolchain

import (
	"context"
	"io"
	"maps"
	"regexp"
)

type Identity struct {
	Version     string
	Target      string
	Fingerprint string
}

var Digest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var component = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,95}$`)

func (g Identity) Valid() bool {
	return component.MatchString(g.Version) && component.MatchString(g.Target) && Digest.MatchString(g.Fingerprint)
}

// Providers return canonical identities so exact equality includes all
// compatibility inputs. Local("") probes PATH. Other paths are SDK roots.
// PrepareLocal reads <id>.tar.gz and writes sdk/ below the staging directory.
// Worker SDKs expose bin/ under /opt/offload-<id> in the pinned image.
type Provider interface {
	Name() string
	Local(dir string) (Identity, error)
	PrepareLocal(stage string, want Identity) error
	Native(ctx context.Context, image string) (Identity, error)
	Export(ctx context.Context, image string, w io.Writer) error
	Fetch(ctx context.Context, image, dir string, want Identity, progress func(string)) error
	ProbeCached(ctx context.Context, image, dir string) (Identity, error)
}

var providers = map[string]Provider{"gcc": gcc{}}

func Lookup(id string) Provider     { return providers[id] }
func Builtins() map[string]Provider { return maps.Clone(providers) }

// SysrootExporter supplies the link-time libraries of the pinned image.
type SysrootExporter interface {
	ExportSysroot(ctx context.Context, image string, w io.Writer) error
}
