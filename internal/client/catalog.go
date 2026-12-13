package client

import (
	"context"
	"errors"
	"strings"
	"time"

	"offload.dev/offload/internal/extensions"
)

// Listing local extensions remains usable offline. Rich and JSON views with
// catalog installations make a best-effort, time-bounded update check.
func (o *options) installed(s extensions.Store, names []string) map[string]extensions.Installation {
	if !o.ui.Rich && !o.ui.JSON {
		return nil
	}
	installed := s.Installed(names)
	for name, rec := range installed {
		if !rec.FromCatalog(name) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		o.ui.Start("Checking for updates", 0)
		all, err := s.CatalogContext(ctx)
		o.ui.Stop()
		if err != nil {
			o.ui.Notice("Update check unavailable  ·  " + err.Error())
		} else {
			s.MarkUpdates(installed, all)
		}
		break
	}
	return installed
}

func (o *options) browse(s extensions.Store, args []string, install bool) error {
	o.ui.Start("Reading signed catalog", 0)
	all, err := s.Catalog()
	o.ui.Stop()
	if err != nil {
		return err
	}
	items := all
	if !o.allVersions {
		items = all.Latest()
	}
	var installed map[string]extensions.Installation
	if o.ui.Rich {
		installed = s.Installed(s.List())
		s.MarkUpdates(installed, all)
	}
	if len(args) == 0 && o.ui.Interactive && !o.yes && !o.allVersions && len(items) > 0 {
		it, err := o.ui.Extension(items, installed, install)
		if err != nil {
			return err
		}
		it, install, err = o.ui.Version(all.Versions(it.Name), installed[it.Name], install)
		if err != nil {
			return err
		}
		source := it.Name + "@" + it.Version
		if it.Unverified {
			source = it.Name + "@latest"
		}
		if install {
			o.ui.Start("Verifying "+source, 0)
			return o.result(s.Install(source, false, ""), "Installed "+source)
		}
		if err = o.ui.Display(it.Name, it); err == nil {
			o.ui.UpdateHint(it.Name, installed[it.Name])
			verified, latest := it.VerifiedVersion, it.LatestVersion
			if verified == "" {
				verified = it.Version
			}
			o.ui.Notice("Install latest verified: offload extension install " + it.Name + "@" + verified)
			if latest != "" && latest != verified && it.LatestIsNewer {
				o.ui.Notice("Install newest repo release (not catalog reviewed): offload extension install " + it.Name + "@latest")
			}
		}
		return err
	}
	if install {
		return errors.New("no extensions in the catalog")
	}
	var found extensions.Releases
	for _, it := range items {
		if len(args) == 0 || strings.Contains(strings.ToLower(it.Name+" "+it.Description), strings.ToLower(args[0])) {
			found = append(found, it)
		}
	}
	return o.ui.Catalog(found, installed, o.allVersions)
}
