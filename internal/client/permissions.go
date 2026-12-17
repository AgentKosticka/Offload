package client

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/workspace"
)

type managedChange struct {
	Default bool
	Line    string
	Created bool
	Hash    string
}

type projectGrant struct {
	ExistingHook bool
	ID           string
	Stamp        string
	Script       string
	Cache        string
	Changes      map[string]managedChange
	Legacy       bool
}

func loadGrant(path string, pkg extensions.Package) (projectGrant, error) {
	g := projectGrant{ID: pkg.Metadata.ID, Changes: map[string]managedChange{}}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	if json.Valid(b) {
		if json.Unmarshal(b, &g) != nil || g.ID != pkg.Metadata.ID || g.Changes == nil {
			return g, fmt.Errorf("invalid permission record for %s", pkg.Metadata.ID)
		}
		return g, nil
	}
	// Older clients saved two digests without an edit log. Only infer the
	// package-specific hook when both digests match. Never infer defaults.
	g.Stamp = string(b)
	g.Legacy = true
	spec := pkg.Integration
	hash := model.Hash(pkg.Files["integration"])
	if spec != nil && g.Stamp == hash+"\n"+model.Hash(model.JSON(spec)) {
		g.Script = spec.Script
		g.Cache = spec.Cache
		g.Changes[spec.Script] = managedChange{Hash: hash}
		for p, line := range spec.Append {
			g.Changes[p] = managedChange{Line: line}
		}
	}
	return g, nil
}

func (o *options) grantPath(root *os.Root, id string) string {
	return filepath.Join(o.dir, "integration", model.Key(root.Name(), id))
}

func (o *options) projectGrants(root *os.Root) ([]projectGrant, error) {
	grants := []projectGrant{}
	if o.Trust[root.Name()] != "" {
		grants = append(grants, projectGrant{ID: "offload.yaml"})
	}
	dir := filepath.Join(o.dir, "integration")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return grants, nil
	}
	if err != nil {
		return nil, err
	}
	// New records remain discoverable even if the package was uninstalled.
	legacy := map[string]bool{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var g projectGrant
		if json.Unmarshal(b, &g) != nil {
			legacy[path] = true
			continue
		}
		if g.ID != "" && path == o.grantPath(root, g.ID) {
			grants = append(grants, g)
		}
	}
	if len(legacy) > 0 {
		store := o.store()
		for _, name := range store.List() {
			pkg, err := store.Load(name)
			if err != nil {
				continue
			}
			path := o.grantPath(root, pkg.Metadata.ID)
			if !legacy[path] {
				continue
			}
			g, err := loadGrant(path, pkg)
			if err != nil {
				return nil, err
			}
			grants = append(grants, g)
		}
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].ID < grants[j].ID })
	return grants, nil
}

type permission struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

func (g projectGrant) describe() permission {
	detail := "Trust project settings from offload.yaml"
	if g.ID != "offload.yaml" {
		detail = "Run " + g.Script + " in local builds"
		if g.Cache != "" {
			detail += " and share " + g.Cache + " with the worker"
		}
		if g.Legacy {
			if g.Script == "" {
				detail = "Older integration. Review project files manually after revoking"
			} else {
				detail += ". Revoking removes the matching hook and script but keeps existing preferences"
			}
		}
	}
	return permission{g.ID, detail}
}

// Remove only an unambiguous managed line. Keep every other user edit.
func undoChange(root *os.Root, path string, c managedChange) (bool, error) {
	if !model.Safe(path) || workspace.Sensitive(path) {
		return false, nil
	}
	for d := filepath.Dir(path); d != "."; d = filepath.Dir(d) {
		st, e := root.Lstat(d)
		if os.IsNotExist(e) {
			return true, nil
		}
		if e != nil {
			return false, e
		}
		if !st.IsDir() {
			return false, nil
		}
	}
	st, e := root.Lstat(path)
	if os.IsNotExist(e) {
		return true, nil
	}
	if e != nil {
		return false, e
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return false, nil
	}
	b, e := root.ReadFile(path)
	if e != nil {
		return false, e
	}
	unchanged := model.Hash(b) == c.Hash
	if c.Line == "" {
		if !unchanged {
			return false, nil
		}
		return true, root.Remove(path)
	}
	if unchanged && c.Created {
		return true, root.Remove(path)
	}
	s := string(b)
	suffix := "\n" + c.Line + "\n"
	lines := strings.SplitAfter(s, "\n")
	index := -1
	for i, line := range lines {
		if strings.TrimRight(line, "\r\n") == c.Line {
			if index != -1 {
				return false, nil
			}
			index = i
		}
	}
	if index < 0 {
		return false, nil
	}
	if strings.HasSuffix(s, suffix) {
		s = strings.TrimSuffix(s, suffix)
	} else {
		lines[index] = ""
		s = strings.Join(lines, "")
	}
	return true, replaceProjectFile(root, path, []byte(s), st.Mode().Perm())
}

func (o *options) revoke(root *os.Root, g projectGrant) ([]string, error) {
	if g.ID == "offload.yaml" {
		delete(o.Trust, root.Name())
		return nil, o.save()
	}
	var warnings []string
	keepScript := g.ExistingHook
	if keepScript {
		warnings = append(warnings, "This project already had an integration hook. Review it manually if you want to stop local builds from running it.")
	}
	if g.Legacy && g.Script == "" {
		warnings = append(warnings, "Check the old integration manually. Its package has changed.")
	}
	// Disconnect the hook before removing its script. A modified hook may
	// still reference the script, so leave both for manual review.
	for p, c := range g.Changes {
		if p == g.Script {
			continue
		}
		ok, err := undoChange(root, p, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			if !c.Default {
				keepScript = true
			}
			warnings = append(warnings, "Review "+p+" manually. It changed after approval.")
		}
	}
	if c, owned := g.Changes[g.Script]; owned {
		if !keepScript {
			ok, err := undoChange(root, g.Script, c)
			if err != nil {
				return nil, err
			}
			if !ok {
				warnings = append(warnings, "Preserved modified script "+g.Script)
			}
		} else {
			warnings = append(warnings, "Kept "+g.Script+" in case it is still referenced.")
		}
	}
	return warnings, os.Remove(o.grantPath(root, g.ID))
}

func (o *options) permissions(args []string) error {
	root, err := openProject()
	if err != nil {
		return err
	}
	defer root.Close()
	all, err := o.projectGrants(root)
	if err != nil {
		return err
	}
	selected := []projectGrant{}
	items := []permission{}
	for _, g := range all {
		if args[0] == "revoke" && g.ID != args[1] && !strings.HasSuffix(g.ID, "/"+args[1]) {
			continue
		}
		selected = append(selected, g)
		items = append(items, g.describe())
	}
	if args[0] == "list" {
		if o.ui.JSON {
			return json.NewEncoder(os.Stdout).Encode(items)
		}
		fmt.Println("Project approvals for", root.Name())
		if len(items) == 0 {
			fmt.Println("No saved approvals.")
		}
		for _, p := range items {
			fmt.Printf("  %s  %s\n", p.Name, p.Detail)
		}
		return nil
	}
	if args[0] == "revoke" && len(items) != 1 {
		return fmt.Errorf("expected one approval for %q, see offload permissions list", args[1])
	}
	var review strings.Builder
	fmt.Fprintf(&review, "Revoke project approvals in %s?\n", root.Name())
	for _, p := range items {
		fmt.Fprintf(&review, "%s — %s\n", p.Name, p.Detail)
	}
	review.WriteString("Offload will undo managed setup edits where safe. Future builds will ask again.")
	if len(items) > 0 && !o.approve(review.String()) {
		return fmt.Errorf("revocation cancelled")
	}
	warnings := []string{}
	for _, g := range selected {
		w, e := o.revoke(root, g)
		if e != nil {
			return e
		}
		warnings = append(warnings, w...)
	}
	if o.ui.JSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"revoked": len(items), "warnings": warnings})
	}
	fmt.Printf("Revoked %d project approval(s).\n", len(items))
	for _, w := range warnings {
		fmt.Println(w)
	}
	return nil
}
