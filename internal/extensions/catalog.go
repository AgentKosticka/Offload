package extensions

import (
	"strings"

	"github.com/Masterminds/semver/v3"
)

// Releases is the verified catalog, newest semantic version first. The first
// match is also the release installed by an unversioned name.
type Releases []Entry

func (all Releases) Latest() Releases {
	var latest Releases
	seen := map[string]bool{}
	for _, e := range all {
		if !seen[e.Name] {
			latest = append(latest, e)
			seen[e.Name] = true
		}
	}
	return latest
}

func (all Releases) Versions(name string) Releases {
	var result Releases
	for _, e := range all {
		if e.Name == name {
			result = append(result, e)
		}
	}
	return result
}

// A catalog update must never silently switch a development link, direct
// package, or GitHub installation to a different source.
func (r Record) FromCatalog(name string) bool {
	base, _, _ := strings.Cut(r.Source, "@")
	return !r.Dev && base == name
}

type Installation struct {
	Record
	Update string
	Err    error
}

func (s Store) Installed(names []string) map[string]Installation {
	installed := make(map[string]Installation, len(names))
	for _, name := range names {
		r, err := s.Get(name)
		installed[name] = Installation{Record: r, Err: err}
	}
	return installed
}

func newer(next, current string) bool {
	v, err := semver.StrictNewVersion(current)
	if err != nil {
		return false
	}
	n, err := semver.StrictNewVersion(next)
	return err == nil && n.GreaterThan(v)
}

func (s Store) MarkUpdates(installed map[string]Installation, all Releases) {
	for _, e := range all.Latest() {
		r, ok := installed[e.Name]
		if !ok || !r.FromCatalog(e.Name) || !newer(e.Version, r.Version) {
			continue
		}
		if p, err := s.Load(e.Name); err == nil && p.Metadata.ID == e.ID {
			r.Update = e.Version
			installed[e.Name] = r
		}
	}
}
