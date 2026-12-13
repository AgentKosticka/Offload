package ui

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
)

func theme(dark bool) *huh.Styles {
	t := huh.ThemeBase(dark)
	t.Group.Title = accent
	t.Group.Description = muted
	t.Focused.Base = t.Focused.Base.BorderForeground(cyan)
	t.Focused.Title = bold
	t.Focused.TextInput.Prompt = accent
	t.Focused.SelectSelector = accent.SetString("› ")
	t.Focused.ErrorMessage = bad
	t.Blurred.FocusedButton = t.Focused.FocusedButton
	t.Blurred.BlurredButton = t.Focused.BlurredButton
	t.Help.ShortKey = bold
	t.Help.ShortDesc = muted
	t.Focused.FocusedButton = accent.Reverse(true).Padding(0, 2).MarginRight(1)
	t.Focused.BlurredButton = muted.Padding(0, 2).MarginRight(1)
	return t
}

func (r *Renderer) programOptions() []tea.ProgramOption {
	options := []tea.ProgramOption{tea.WithInput(os.Stdin), tea.WithOutput(r.err)}
	if !r.color {
		options = append(options, tea.WithColorProfile(colorprofile.ASCII))
	}
	return options
}

func (r *Renderer) form(title string, fields ...huh.Field) error {
	if !r.Interactive {
		return errors.New("interactive terminal required")
	}
	keys := huh.NewDefaultKeyMap()
	keys.Quit.SetKeys("ctrl+c", "esc")
	keys.Select.SetFilter.SetKeys("ctrl+f")
	keys.Select.SetFilter.SetHelp("ctrl+f", "set filter")
	keys.Select.ClearFilter.SetKeys("ctrl+f")
	keys.Select.ClearFilter.SetHelp("ctrl+f", "clear filter")
	group := huh.NewGroup(fields...).Title("◆ OFFLOAD  /  " + title).Description("Esc to cancel")
	err := huh.NewForm(group).WithTheme(huh.ThemeFunc(theme)).WithKeyMap(keys).
		WithProgramOptions(r.programOptions()...).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return errors.New("cancelled")
	}
	return err
}

func (r *Renderer) Confirm(text string) (bool, error) {
	// Leave the full review in scrollback, even if it exceeds the screen.
	fmt.Fprintln(r.err, r.paint("  "+warn.Render("Review permissions")+"\n\n  "+
		strings.ReplaceAll(clean(text), "\n", "\n  ")+"\n"))
	var yes bool
	err := r.form("Approval", huh.NewConfirm().Title("Proceed?").Affirmative("Confirm").Negative("Cancel").Value(&yes))
	return yes, err
}

func (r *Renderer) SetupReview(name, target, image string, makeDefault bool) string {
	def := "No"
	if makeDefault {
		def = "Yes"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Server       %s\nDestination  %s\nImage        %s\nDefault      %s\n", name, target, image, def)
	for _, step := range []string{"Check rootless Docker and install missing user tools.", "Use sudo for apt prerequisites and login lingering if needed.", "Deploy the server under ~/offload."} {
		fmt.Fprint(&b, "\n• ", strings.ReplaceAll(ansi.Wrap(step, max(16, r.width()-5), ""), "\n", "\n  "))
	}
	return b.String()
}

func (r *Renderer) Setup(target, name *string, makeDefault *bool, validate func(string) error) error {
	fields := []huh.Field{huh.NewInput().Title("SSH destination").Placeholder("builder@host").Value(target).Validate(validate)}
	if *name == "" {
		fields = append(fields, huh.NewInput().Title("Server name").Placeholder("Use the hostname").Value(name).Validate(func(s string) error {
			if s != "" && !model.Name.MatchString(s) {
				return errors.New("Use a name such as lab or build-01")
			}
			return nil
		}))
	}
	fields = append(fields, huh.NewConfirm().Title("Make this the default server?").Value(makeDefault))
	return r.form("Connect a server", fields...)
}

func (r *Renderer) Project(image, extension *string, names []string) error {
	var fields []huh.Field
	if len(names) > 0 && *extension == "" {
		opts := []huh.Option[string]{huh.NewOption("Detect automatically", "")}
		for _, n := range names {
			if model.Name.MatchString(n) {
				opts = append(opts, huh.NewOption(n, n))
			}
		}
		fields = append(fields, huh.NewSelect[string]().Title("Extension").Options(opts...).Height(min(6, len(opts)+1)).Value(extension))
	}
	fields = append(fields, huh.NewInput().Title("Worker image (optional)").Placeholder("Use the extension or default image").Value(image).Validate(func(s string) error {
		if s != "" && !model.Image.MatchString(s) {
			return errors.New("Invalid image name")
		}
		return nil
	}))
	return r.form("Create offload.yaml", fields...)
}

func (r *Renderer) Server(servers map[string]string, def string) (string, error) {
	if len(servers) == 0 {
		return "", errors.New("configure a server with offload setup")
	}
	var opts []huh.Option[string]
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		label := line(name + "  ·  " + servers[name])
		if name == def {
			label += "  ● Default"
		}
		opts = append(opts, huh.NewOption(label, name))
	}
	err := r.form("Servers", huh.NewSelect[string]().Title("Choose the default server").Value(&def).Options(opts...).Height(min(10, len(opts)+1)))
	return def, err
}

// InstallReview keeps every declared permission and image in the review,
// including multiple images, long digests and control characters in paths.
func InstallReview(id string, record extensions.Record) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Install %s@%s\nSource          %q\n", id, record.Version, record.Source)
	if record.Dev {
		fmt.Fprintf(&b, "Local link      %q\n", record.Path)
	} else {
		fmt.Fprintf(&b, "SHA256          %s\n", record.Digest)
	}
	for _, image := range record.Images {
		fmt.Fprintf(&b, "Worker image    %q\n", image)
	}
	p := record.Permissions
	fmt.Fprintf(&b, "\nRemote network  %t\nProject read    %q\nArtifact write  %q", p.RemoteNetwork, p.ProjectRead, p.ArtifactWrite)
	return b.String()
}
