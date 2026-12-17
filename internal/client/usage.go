package client

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	"offload.dev/offload/internal/model"
)

// The same positional argument definitions drive validation and command help.
// Options are parsed separately so they can appear on either side of the verb.
type commandSpec struct {
	usage, description string
	min, max           int // -1 means no upper bound
}

var groups = map[string][]commandSpec{
	"permissions": {
		{"list", "Show approvals for this project", 0, 0},
		{"revoke NAME", "Revoke an integration or offload.yaml trust", 1, 1},
		{"reset", "Revoke all approvals for this project", 0, 0},
	},
	"extension": {
		{"search [TEXT] [--all-versions]", "Compare latest verified and repository releases", 0, 1},
		{"install [NAME[@VERSION|latest]]", "Install a verified or newest repository release", 0, 1},
		{"list", "List installed versions and updates", 0, 0},
		{"info NAME", "Inspect source and permissions", 1, 1},
		{"update NAME", "Update from the original source", 1, 1},
		{"rollback NAME", "Restore the previous release", 1, 1},
		{"remove NAME", "Uninstall an extension", 1, 1},
		{"bind NAME IMMUTABLE_IMAGE", "Set the server image by digest", 2, 2},
		{"new [PUBLISHER/]NAME", "Create a starter extension", 1, 1},
		{"validate DIR", "Check the extension manifest", 1, 1},
		{"test DIR [FIXTURE…]", "Test detection and planning", 1, -1},
		{"pack DIR", "Create extension.offload", 1, 1},
		{"publish [DIR] [--dry-run] [--submit]", "Preview or publish a signed release", 0, 1},
		{"keygen PRIVATE_KEY", "Generate a signing key pair", 1, 1},
		{"sign PRIVATE_KEY FILE", "Sign a file", 2, 2},
	},
	"server": {
		{"list", "Show configured servers", 0, 0},
		{"add NAME USER@HOST", "Connect to an existing deployment", 2, 2},
		{"default [NAME]", "Choose the default server", 0, 1},
		{"setup NAME [--image IMAGE]", "Deploy to a configured server", 1, 1},
		{"remove NAME", "Remove a local connection", 1, 1},
	},
	"config": {
		{"show", "Show client settings", 0, 0},
		{"set image|index|index-key VALUE", "Set the default image, catalog or verification key", 2, 2},
	},
	"cache":     {{"list", "List remote caches", 0, 0}, {"prune", "Remove remote caches", 0, 0}},
	"workspace": {{"list", "List remote workspaces", 0, 0}, {"remove ID", "Delete a remote workspace", 1, 1}},
}

var single = map[string]commandSpec{
	"setup":   {"setup [USER@HOST] [--name NAME] [--image IMAGE]", "Connect and deploy a server", 0, 1},
	"init":    {"init [--image IMAGE]", "Create offload.yaml", 0, 0},
	"doctor":  {"doctor [--server NAME]", "Check connectivity and server limits", 0, 0},
	"version": {"version", "Show CLI and protocol versions", 0, 0},
	"jobs":    {"jobs [--watch]", "List jobs or monitor them interactively", 0, 0},
	"logs":    {"logs JOB_ID", "Replay and follow job output", 1, 1},
	"cancel":  {"cancel JOB_ID", "Request cancellation of a job", 1, 1},
	"fetch":   {"fetch JOB_ID [--output-dir DIR] [--overwrite]", "Download job artifacts", 1, 1},
}

func (c commandSpec) check(prefix string, n int) error {
	if n < c.min || c.max >= 0 && n > c.max {
		return fmt.Errorf("expected offload %s%s", prefix, c.usage)
	}
	return nil
}

var imageDigest = regexp.MustCompile("(^|@)sha256:[a-f0-9]{64}$")

func (o *options) validateArgs(a, raw []string) error {
	if o.dev && (len(a) < 2 || a[0] != "extension" || a[1] != "install") {
		return errors.New("--dev requires extension install DIR")
	}
	if o.allVersions && (len(a) < 2 || a[0] != "extension" || a[1] != "search") {
		return errors.New("--all-versions is only valid for extension search")
	}
	if len(a) == 0 {
		return nil
	}
	name := a[0]
	if name == "plan" {
		if len(a) == 1 && len(raw) > 0 || len(a) == 2 && len(raw) == 0 {
			return nil
		}
		return errors.New("expected offload plan ACTION or offload plan -- COMMAND")
	}
	if len(raw) > 0 {
		return errors.New("use either an action or -- COMMAND")
	}
	if spec, ok := single[name]; ok {
		if err := spec.check("", len(a)-1); err != nil {
			return err
		}
		if name == "setup" {
			if len(a) == 1 && (!o.ui.Interactive || o.yes) {
				return errors.New("provide a setup destination such as user@host")
			}
			if len(a) == 2 {
				if _, err := ssh(a[1], "true"); err != nil {
					return err
				}
			}
			if o.setupName != "" && !model.Name.MatchString(o.setupName) {
				return errors.New("invalid server name")
			}
			if o.image != "" && !model.Image.MatchString(o.image) {
				return errors.New("invalid setup image")
			}
		}
		if (name == "logs" || name == "cancel" || name == "fetch") && !model.Name.MatchString(a[1]) {
			return errors.New("invalid job ID")
		}
		return nil
	}
	commands, ok := groups[name]
	if !ok {
		if len(a) != 1 {
			return errors.New("provide a single action or -- COMMAND")
		}
		// Do not reject project-defined actions just because they are not
		// built-ins. With no extensions, no action can be resolved.
		if !o.local && len(o.store().List()) == 0 {
			return fmt.Errorf("unknown action %q, install an extension or use -- COMMAND", name)
		}
		return nil
	}
	guided := o.ui.Interactive && !o.yes
	if len(a) == 1 {
		if name == "config" || name == "server" && guided {
			return nil
		}
		return fmt.Errorf("missing %s subcommand", name)
	}
	for _, c := range commands {
		verb, _, _ := strings.Cut(c.usage, " ")
		if a[1] != verb {
			continue
		}
		if err := c.check(name+" ", len(a)-2); err != nil {
			return err
		}
		switch name {
		case "server":
			if verb == "default" && len(a) == 2 && !guided {
				return errors.New("provide a default server name")
			}
			if verb == "add" {
				if _, err := ssh(a[3], ""); err != nil {
					return err
				}
			}
			if verb == "setup" && o.image != "" && !model.Image.MatchString(o.image) {
				return errors.New("invalid setup image")
			}
			if len(a) > 2 && !model.Name.MatchString(a[2]) {
				return errors.New("invalid server name")
			}
		case "config":
			if verb == "set" && a[2] != "image" && a[2] != "index" && a[2] != "index-key" {
				return fmt.Errorf("unknown setting %q", a[2])
			}
		case "extension":
			switch verb {
			case "install":
				if len(a) == 2 {
					if !guided || o.dev {
						return errors.New("provide an extension name or package source")
					}
				} else if !o.dev {
					return validateSource(a[2])
				}
			case "new":
				owner, n, ok := strings.Cut(a[2], "/")
				if !model.Name.MatchString(owner) || ok && !model.Name.MatchString(n) {
					return errors.New("invalid extension name, use [PUBLISHER/]NAME")
				}
			case "bind", "info", "update", "remove", "rollback":
				if !model.Name.MatchString(a[2]) {
					return errors.New("provide the extension name without a version")
				}
				if verb == "bind" && (!model.Image.MatchString(a[3]) || !imageDigest.MatchString(a[3])) {
					return errors.New("use an immutable image with a SHA256 digest")
				}
			}
		case "workspace":
			if verb == "remove" && !model.Name.MatchString(a[2]) {
				return errors.New("invalid workspace ID")
			}
		}
		return nil
	}
	return fmt.Errorf("unknown %s command %q", name, a[1])
}

func validateSource(source string) error {
	switch {
	case strings.HasPrefix(source, "github:"):
		owner, repo, _ := strings.Cut(strings.TrimPrefix(source, "github:"), "/")
		if !model.Name.MatchString(owner) || !model.Name.MatchString(repo) {
			return errors.New("expected github:OWNER/REPOSITORY")
		}
	case strings.HasPrefix(source, "https://"), strings.HasSuffix(source, ".offload"):
	default:
		name, version, pinned := strings.Cut(source, "@")
		if !model.Name.MatchString(name) {
			return errors.New("invalid extension name or package source")
		}
		if pinned {
			if version != "latest" {
				if _, err := semver.StrictNewVersion(version); err != nil {
					return errors.New("use NAME@VERSION with a semantic version such as 1.2.3, or NAME@latest")
				}
			}
		}
	}
	return nil
}

func commandHelp(args []string) (string, [][]string, string) {
	if len(args) == 0 {
		return "", nil, ""
	}
	name := args[0]
	if spec, ok := single[name]; ok {
		return name, [][]string{{"offload " + spec.usage, spec.description}}, ""
	}
	commands := groups[name]
	if len(commands) == 0 {
		return "", nil, ""
	}
	var rows [][]string
	for _, c := range commands {
		rows = append(rows, []string{c.usage, c.description})
	}
	var examples string
	if name == "extension" {
		examples = "offload extension search cmake   ·   offload extension install cmake"
		if len(args) > 1 && args[1] == "install" {
			examples = "offload extension install cmake@VERSION\noffload extension install cmake@latest\noffload extension install --dev DIR\noffload extension install github:OWNER/REPO\noffload extension install https://example.org/extension.offload\noffload extension install ./extension.offload"
		}
	}
	return name, rows, examples
}
