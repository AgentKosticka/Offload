package ui

import (
	"fmt"
	"strings"

	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"offload.dev/offload/internal/extensions"
)

func (r *Renderer) Installed(names []string, installed map[string]extensions.Installation) error {
	type row struct {
		Name           string `json:",omitempty"`
		Version        string `json:",omitempty"`
		LatestVerified string `json:",omitempty"`
		Latest         string `json:",omitempty"`
		LatestIsNewer  bool   `json:",omitempty"`
		Source         string `json:",omitempty"`
		Update         string `json:",omitempty"`
	}
	value := make([]row, 0, len(names))
	for _, n := range names {
		rec := installed[n]
		latest := rec.Latest
		if latest == "" && rec.LatestError != "" {
			latest = "Unavailable"
		}
		source := "Direct"
		if rec.FromCatalog(n) {
			source = "Catalog"
		}
		if rec.Dev {
			source = "Local"
		}
		if rec.Err != nil {
			source = "Unreadable"
		}
		value = append(value, row{Name: n, Version: rec.Version, LatestVerified: rec.LatestVerified, Latest: latest, LatestIsNewer: rec.LatestIsNewer, Source: source, Update: rec.Update})
	}
	return r.Result(value, func() string {
		var rows [][]string
		updates := false
		for _, n := range names {
			rec := installed[n]
			source := line(rec.Source)
			if rec.FromCatalog(n) {
				source = "Catalog"
			}
			if rec.Dev {
				source = "Local · " + line(rec.Path)
			}
			if rec.Err != nil {
				source = bad.Render("Unreadable record")
			}
			status := ""
			if rec.Update != "" {
				status = warn.Render("↑ Update " + rec.Update)
				updates = true
			}
			verified, latest := rec.LatestVerified, rec.Latest
			if rec.LatestError != "" {
				latest = "Unavailable"
			}
			rows = append(rows, []string{line(n), line(rec.Version), line(verified), line(latest), source, status})
		}
		if len(rows) == 0 {
			return heading("Extensions") + "\n\n  No extensions installed. Try " + accent.Render("offload extension search") + "."
		}
		view := heading("Extensions") + "\n\n" + r.grid([]string{"NAME", "INSTALLED", "VERIFIED", "LATEST", "SOURCE", ""}, rows)
		view += "\n\n  " + muted.Render("A different LATEST version is not catalog reviewed. Use offload extension install NAME@latest to opt in.")
		if updates {
			view += "\n\n  " + accent.Render("Upgrade") + "  offload extension update NAME"
		}
		return view
	})
}

func releaseStatus(it extensions.Entry, installed map[string]extensions.Installation) string {
	rec, ok := installed[it.Name]
	switch {
	case !ok || rec.Err != nil:
		return ""
	case rec.Dev:
		return "Local " + line(rec.Version)
	case rec.Update == it.Version:
		return "↑ Update from " + line(rec.Version)
	case rec.Version == it.Version:
		return "● Installed"
	default:
		return "Installed " + line(rec.Version)
	}
}

func (r *Renderer) Catalog(items extensions.Releases, installed map[string]extensions.Installation, all bool) error {
	type row struct {
		Name           string
		Version        string `json:",omitempty"`
		LatestVerified string `json:",omitempty"`
		Latest         string `json:",omitempty"`
		LatestIsNewer  bool   `json:",omitempty"`
		State          string `json:",omitempty"`
		Repository     string `json:",omitempty"`
		Description    string `json:",omitempty"`
	}
	value := make([]row, 0, len(items))
	for _, it := range items {
		state := "Verified"
		if it.Unverified {
			state = "Latest release · not catalog reviewed"
		} else if it.Version == it.VerifiedVersion {
			state = "Latest verified"
			if it.LatestIsNewer {
				state += " · newer repository release not catalog reviewed"
			}
		}
		latest := it.LatestVersion
		if it.Unverified {
			latest = it.Version
		}
		if latest == "" && it.LatestError != "" {
			latest = "Unavailable"
		}
		value = append(value, row{Name: it.Name, Version: it.Version, LatestVerified: it.VerifiedVersion,
			Latest: latest, LatestIsNewer: it.LatestIsNewer, State: state, Repository: it.Repository, Description: it.Description})
	}
	return r.Result(value, func() string {
		var rows [][]string
		for _, it := range items {
			status := releaseStatus(it, installed)
			if it.Unverified {
				status = "Newest release · not catalog reviewed"
			} else if it.Version == it.VerifiedVersion {
				if status == "" {
					status = "Latest verified"
				} else {
					status = "Latest verified · " + status
				}
				if it.LatestIsNewer {
					status += " · newer repository release not catalog reviewed"
				}
			}
			if strings.Contains(status, "↑") || strings.Contains(status, "not catalog reviewed") {
				status = warn.Render(status)
			} else if status != "" {
				status = good.Render(status)
			}
			if all {
				rows = append(rows, []string{it.Name, it.Version, status, line(it.Description)})
			} else {
				latest := it.LatestVersion
				if latest == "" && it.LatestError != "" {
					latest = "Unavailable"
				}
				rows = append(rows, []string{it.Name, it.Version, latest, status})
			}
		}
		title := "VERIFIED VERSION"
		if all {
			title = "VERSION"
		}
		if len(rows) == 0 {
			return heading("Extensions") + "\n\n  No matching extensions."
		}
		headers := []string{"NAME", title, "STATUS", "DESCRIPTION"}
		if !all {
			headers = []string{"NAME", "LATEST VERIFIED", "LATEST", "STATUS"}
		}
		view := heading("Extensions") + "\n\n" + r.grid(headers, rows)
		if !all {
			view += "\n\n  " + muted.Render("A different LATEST version is not catalog reviewed; @latest verifies the trusted publisher signature.")
			view += "\n  " + muted.Render("Older releases  ·  offload extension search NAME --all-versions")
		}
		return view + "\n  " + accent.Render("Install") + "  offload extension install NAME[@VERSION]"
	})
}

// Extension shows one row per extension. Opening the version list is an
// explicit choice, separate from inspecting a result or approving an install.
func (r *Renderer) Extension(latest extensions.Releases, installed map[string]extensions.Installation, install bool) (extensions.Entry, error) {
	title := "Choose an extension to inspect"
	if install {
		title = "Choose an extension to install"
	}
	var opts []huh.Option[int]
	width := max(18, r.width()-6)
	for i, it := range latest {
		label := it.Name + "  verified " + it.Version
		if it.LatestVersion != "" && it.LatestVersion != it.Version {
			label += "  ·  repo latest " + it.LatestVersion
		}
		if status := releaseStatus(it, installed); status != "" {
			label += "  " + status
		}
		label += "  ·  " + line(it.Description)
		opts = append(opts, huh.NewOption(ansi.Truncate(label, width, "…"), i))
	}
	var index int
	err := r.form("Extensions", huh.NewSelect[int]().Title(title).Description("Press / to filter").Options(opts...).Height(min(12, len(opts)+2)).Value(&index))
	if err != nil {
		return extensions.Entry{}, err
	}
	return latest[index], nil
}

func (r *Renderer) Version(versions extensions.Releases, rec extensions.Installation, install bool) (extensions.Entry, bool, error) {
	if len(versions) == 0 {
		return extensions.Entry{}, false, fmt.Errorf("no releases available")
	}
	verified := versions.VerifiedVersions(versions[0].Name)
	if len(verified) == 0 {
		return extensions.Entry{}, false, fmt.Errorf("no verified versions available")
	}
	latest := verified[0]
	repoLatest, hasRepoLatest := versions.RepositoryLatest(latest.Name)
	newRepoRelease := hasRepoLatest && repoLatest.LatestIsNewer
	if len(verified) == 1 && !newRepoRelease {
		return latest, install, nil
	}
	if !install {
		var action string
		opts := []huh.Option[string]{
			huh.NewOption("Show latest verified release details", "details"),
			huh.NewOption("Install latest verified  ·  "+latest.Version, "verified"),
		}
		if newRepoRelease {
			opts = append(opts, huh.NewOption("Install newest repo release  ·  "+repoLatest.Version+" (not catalog reviewed)", "repo-latest"))
		}
		if len(verified) > 1 {
			opts = append(opts, huh.NewOption("Choose an older verified release", "older"))
		}
		err := r.form(latest.Name, huh.NewSelect[string]().Title(latest.Name+"  ·  verified "+latest.Version).
			Description(line(latest.Description)).Options(opts...).Value(&action))
		if err != nil || action != "older" {
			if action == "repo-latest" {
				return repoLatest, true, err
			}
			return latest, action == "verified", err
		}
		verified = verified[1:]
		newRepoRelease = false
	}
	choices := append(extensions.Releases(nil), verified...)
	if newRepoRelease {
		choices = append(choices, repoLatest)
	}
	var opts []huh.Option[int]
	for i, it := range choices {
		label := it.Version
		if it.Unverified {
			label += "  ·  Latest repo release (not catalog reviewed)"
		} else if it.Version == latest.Version {
			label += "  ·  Latest verified"
		}
		if it.Version == rec.Version {
			label += "  ● Installed"
		}
		opts = append(opts, huh.NewOption(label, i))
	}
	var index int
	err := r.form("Install "+latest.Name, huh.NewSelect[int]().Title("Choose a version").Options(opts...).Height(min(12, len(opts)+1)).Value(&index))
	if err != nil {
		return extensions.Entry{}, false, err
	}
	return choices[index], true, nil
}

func (r *Renderer) UpdateHint(name string, rec extensions.Installation) {
	if rec.Update != "" {
		fmt.Fprintln(r.err, r.paint("  "+warn.Render("↑ Update available")+"  "+line(rec.Version)+" → "+rec.Update+"\n  offload extension update "+line(name)))
	}
	if rec.LatestVerified != "" {
		latest := rec.Latest
		if latest == "" && rec.LatestError != "" {
			latest = "unavailable"
		}
		message := "  Latest verified " + rec.LatestVerified + "  ·  latest " + latest
		if rec.LatestIsNewer {
			message += " (not catalog reviewed)\n  offload extension install " + line(name) + "@latest"
		}
		fmt.Fprintln(r.err, r.paint(muted.Render(message)))
	}
}
