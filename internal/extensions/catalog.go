package extensions

import (
	"strings"

	"github.com/Masterminds/semver/v3"
)

// Releases contains signed catalog entries and, when available, a separate
// repository-latest entry. Latest filters to the signed catalog channel so an
// unversioned install remains the latest verified release.
type Releases []Entry

func (all Releases) Latest() Releases {
	var latest Releases
	seen := map[string]bool{}
	for _, e := range all {
		if !e.Unverified && !seen[e.Name] {
			latest = append(latest, e)
			seen[e.Name] = true
		}
	}
	return latest
}

func (all Releases) VerifiedLatest(name string) (Entry, bool) {
	for _, e := range all.Latest() {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

func (all Releases) RepositoryLatest(name string) (Entry, bool) {
	for _, e := range all {
		if e.Name == name && e.Latest {
			return e, true
		}
	}
	return Entry{}, false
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

func (all Releases) VerifiedVersions(name string) Releases {
	var result Releases
	for _, e := range all {
		if e.Name == name && !e.Unverified {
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
	Update, LatestVerified, Latest string
	LatestError                    string
	LatestIsNewer                  bool
	Err                            error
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
	for name, r := range installed {
		if !r.FromCatalog(name) {
			continue
		}
		if verified, ok := all.VerifiedLatest(name); ok {
			r.LatestVerified = verified.Version
		}
		if latest, ok := all.RepositoryLatest(name); ok {
			r.Latest = latest.Version
			r.LatestIsNewer = latest.LatestIsNewer
		} else if verified, ok := all.VerifiedLatest(name); ok {
			r.LatestError = verified.LatestError
		}
		installed[name] = r
	}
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
