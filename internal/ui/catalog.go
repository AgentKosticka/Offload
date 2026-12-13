package ui

import (
	"fmt"
	"strings"

	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"offload.dev/offload/internal/extensions"
)

func (r *Renderer) Installed(names []string, installed map[string]extensions.Installation) error {
	return r.Result(names, func() string {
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
			rows = append(rows, []string{line(n), line(rec.Version), source, status})
		}
		if len(rows) == 0 {
			return heading("Extensions") + "\n\n  No extensions installed. Try " + accent.Render("offload extension search") + "."
		}
		view := heading("Extensions") + "\n\n" + r.grid([]string{"NAME", "INSTALLED", "SOURCE", ""}, rows)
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
	return r.Result(items, func() string {
		var rows [][]string
		for _, it := range items {
			status := releaseStatus(it, installed)
			if strings.HasPrefix(status, "↑") {
				status = warn.Render(status)
			} else if status != "" {
				status = good.Render(status)
			}
			rows = append(rows, []string{it.Name, it.Version, status, line(it.Description)})
		}
		title := "LATEST"
		if all {
			title = "VERSION"
		}
		if len(rows) == 0 {
			return heading("Extensions") + "\n\n  No matching extensions."
		}
		view := heading("Extensions") + "\n\n" + r.grid([]string{"NAME", title, "STATUS", "DESCRIPTION"}, rows)
		if !all {
			view += "\n\n  " + muted.Render("Older releases  ·  offload extension search NAME --all-versions")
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
		label := it.Name + "  " + it.Version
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
	latest := versions[0]
	if len(versions) == 1 {
		return latest, install, nil
	}
	if !install {
		var action string
		err := r.form(latest.Name, huh.NewSelect[string]().Title(latest.Name+"  ·  "+latest.Version).
			Description(line(latest.Description)).Options(
			huh.NewOption("Show release details", "details"),
			huh.NewOption("Install latest  ·  "+latest.Version, "latest"),
			huh.NewOption("Choose an older release", "older")).Value(&action))
		if err != nil || action != "older" {
			return latest, action == "latest", err
		}
		versions = versions[1:]
	}
	var opts []huh.Option[int]
	for i, it := range versions {
		label := it.Version
		if it.Version == latest.Version {
			label += "  ·  Latest"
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
	return versions[index], true, nil
}

func (r *Renderer) UpdateHint(name string, rec extensions.Installation) {
	if rec.Update != "" {
		fmt.Fprintln(r.err, r.paint("  "+warn.Render("↑ Update available")+"  "+line(rec.Version)+" → "+rec.Update+"\n  offload extension update "+line(name)))
	}
}
