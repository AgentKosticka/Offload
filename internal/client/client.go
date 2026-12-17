package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"

	"offload.dev/offload"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/ui"
	"offload.dev/offload/internal/wire"
	"offload.dev/offload/internal/workspace"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

type Config struct {
	Servers                         map[string]string
	Bindings                        map[string]string
	Default, Image, Index, IndexKey string
	Trust                           map[string]string
}
type options struct {
	ui                 *ui.Renderer
	promptErr          error
	reselectCompiler   bool
	requireHostVersion bool
	help               func() string
	stdin              *bufio.Reader
	allVersions        bool
	setupName          string
	dryRun, submit     bool
	Config
	dir, server, image, extension, outputDir, memory, timeout        string
	cpus                                                             int
	yes, watch, network, overwrite, noFetch, detach, local, dev, pty bool
	outputs, excludes                                                []string
	inputs                                                           map[string]string
}

func (o *options) stdinReader() *bufio.Reader {
	if o.stdin == nil {
		o.stdin = bufio.NewReader(os.Stdin)
	}
	return o.stdin
}

func (o *options) approve(s string) bool {
	o.ui.Stop()
	if o.yes {
		return true
	}
	if o.ui.NonInteractive {
		o.promptErr = errors.New("approval required in non-interactive mode. Review interactively before using --yes")
		return false
	}
	if o.ui.JSON {
		o.ui.Event(model.Event{Kind: "prompt", Text: s})
		for {
			line, err := o.stdinReader().ReadString('\n')
			if err != nil && len(line) == 0 {
				return false
			}
			var ev model.Event
			if json.Unmarshal([]byte(line), &ev) == nil {
				switch ev.Kind {
				case "resize", "stdin":
					// PTY traffic can arrive while the editor is asking for consent.
					continue
				case "prompt":
					line = ev.Text
				default:
					return false
				}
			}
			ans := strings.TrimSpace(line)
			return strings.EqualFold(ans, "yes") || strings.EqualFold(ans, "y")
		}
	}
	if o.ui.Interactive {
		var yes bool
		yes, o.promptErr = o.ui.Confirm(s)
		return o.promptErr == nil && yes
	}
	fmt.Fprintln(os.Stderr, s)
	fmt.Fprint(os.Stderr, "Type yes to confirm: ")
	b, _ := o.stdinReader().ReadString('\n')
	return strings.TrimSpace(b) == "yes"
}
func (o *options) store() extensions.Store {
	s := extensions.Store{Dir: o.dir, Index: o.Index, Key: o.IndexKey, Approve: o.approve}
	if o.ui.Interactive {
		s.InstallPrompt = ui.InstallReview
	}
	return s
}
func (o *options) save() error { return workspace.Atomic(o.dir+"/config.json", model.JSON(o.Config)) }
func (o *options) result(err error, text string) error {
	o.ui.Stop()
	if err == nil {
		o.ui.Success(text)
	}
	return err
}

var targetRE = regexp.MustCompile("^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9_][a-zA-Z0-9_.-]*$")

func ssh(target, cmd string) (*exec.Cmd, error) {
	return sshContext(context.Background(), target, cmd)
}
func sshContext(ctx context.Context, target, cmd string) (*exec.Cmd, error) {
	if !strings.HasPrefix(target, "ssh://") {
		target = "ssh://" + target
	}
	u, e := url.Parse(target)
	if e != nil || u.Scheme != "ssh" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("expected ssh://[user@]host[:port]")
	}
	dest := u.Hostname()
	if u.User != nil {
		dest = u.User.String() + "@" + dest
	}
	if !targetRE.MatchString(dest) {
		return nil, errors.New("invalid SSH destination")
	}
	a := []string{"-T", "-o", "ConnectTimeout=8", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no"}
	if u.Port() != "" {
		a = append(a, "-p", u.Port())
	}
	return exec.CommandContext(ctx, "ssh", append(a, dest, cmd)...), nil
}

type session struct {
	*wire.Conn
	cmd   *exec.Cmd
	in    io.WriteCloser
	hello model.Event
}

func (s *session) close() {
	s.in.Close()
	if s.cmd.Process != nil {
		s.cmd.Process.Kill()
	}
	s.cmd.Wait()
}
func (o *options) connect() (*session, error) {
	return o.connectContext(context.Background(), os.Stderr, false)
}
func (o *options) connectContext(ctx context.Context, stderr io.Writer, foregroundJob bool) (*session, error) {
	dest := o.Servers[o.server]
	if dest == "" {
		return nil, errors.New("configure a server with offload setup user@host")
	}
	cmd, e := sshContext(ctx, dest, rootlessEnv+"docker exec -i offload-server offloadd bridge")
	if e != nil {
		return nil, e
	}
	// The terminal broadcasts Ctrl+C to the whole foreground process group.
	// Keep the bridge alive while the client requests cancellation over a
	// second connection and waits for the server's actual exit status.
	if foregroundJob {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	}
	cmd.Stderr = stderr
	r, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	w, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	s := &session{wire.New(r, w), cmd, w, model.Event{}}
	if e = s.Read(&s.hello); e != nil {
		s.close()
		return nil, fmt.Errorf("cannot reach %s, check SSH and offload-server: %w", o.server, e)
	}
	if s.hello.Kind != "hello" || s.hello.Code != model.Protocol {
		s.close()
		return nil, errors.New("incompatible server protocol")
	}
	return s, nil
}
func (o *options) admin(a []string) error {
	switch a[0] {
	case "setup":
		if len(a) == 1 && o.ui.Interactive && !o.yes {
			var target string
			makeDefault := true
			if err := o.ui.Setup(&target, &o.setupName, &makeDefault, func(s string) error {
				_, err := ssh(s, "true")
				return err
			}); err != nil {
				return err
			}
			return o.onboard(target, o.setupName, makeDefault)
		}
		return o.onboard(a[1], o.setupName, true)
	case "version":
		return o.ui.Display("Version", map[string]any{"core": model.Version, "protocol": model.Protocol, "extensions": model.API})
	case "config":
		if len(a) == 1 || a[1] == "show" {
			return o.ui.Display("Configuration", o.Config)
		}
		switch a[2] {
		case "image":
			o.Image = a[3]
		case "index":
			o.Index = a[3]
		case "index-key":
			o.IndexKey = a[3]
		default:
			return errors.New("unknown setting")
		}
		return o.result(o.save(), "Saved "+a[2])
	case "server":
		if o.ui.Interactive && !o.yes && (len(a) == 1 || len(a) == 2 && a[1] == "default") {
			name, err := o.ui.Server(o.Servers, o.Default)
			if err != nil {
				return err
			}
			a = []string{"server", "default", name}
		}
		if a[1] == "list" {
			return o.ui.Servers(o.Servers, o.Default)
		}
		n := a[2]
		if a[1] == "add" {
			o.Servers[n] = a[3]
			if o.Default == "" {
				o.Default = n
			}
			return o.result(o.save(), "Added server "+n)
		}
		dest := o.Servers[n]
		if dest == "" {
			return errors.New("unknown server")
		}
		switch a[1] {
		case "default":
			o.Default = n
		case "remove":
			delete(o.Servers, n)
			if o.Default == n {
				o.Default = ""
			}
		case "setup":
			image := o.image
			if image == "" {
				image = "offload-server:local"
			}
			if !model.Image.MatchString(image) {
				return errors.New("invalid image")
			}
			if !o.approve("Deploy " + image + " using rootless Compose to " + dest + " in ~/offload?") {
				return errors.New("declined")
			}
			return o.result(setup(dest, image, o.image == ""), "Deployed server "+n)
		default:
			return errors.New("unknown server action")
		}
		return o.result(o.save(), map[string]string{"default": "Default server  ", "remove": "Removed server  "}[a[1]]+n)
	case "init":
		guided := o.ui.Interactive && !o.yes && o.image == ""
		if guided {
			if err := o.ui.Project(&o.image, &o.extension, o.store().List()); err != nil {
				return err
			}
		}
		contents := "image: " + o.image + "\n"
		if guided && o.extension != "" {
			if !model.Name.MatchString(o.extension) {
				return errors.New("invalid extension name")
			}
			contents += "extension: " + o.extension + "\n"
		}
		f, e := os.OpenFile("offload.yaml", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			return e
		}
		defer f.Close()
		_, e = f.WriteString(contents)
		return o.result(e, "Created offload.yaml")
	case "extension":
		return o.extensionCLI(a[1:])
	}
	return nil
}
func (o *options) extensionCLI(a []string) error {
	s := o.store()
	op := a[0]
	a = a[1:]
	if op == "publish" {
		if len(a) == 0 {
			return o.publish(".")
		}
		return o.publish(a[0])
	}
	if op == "list" {
		names := s.List()
		return o.ui.Installed(names, o.installed(s, names))
	}
	chooseInstall := op == "install" && len(a) == 0 && o.ui.Interactive && !o.yes && !o.dev
	if op == "search" || chooseInstall {
		return o.browse(s, a, chooseInstall)
	}
	n := a[0]
	switch op {
	case "bind":
		p, e := s.Load(n)
		if e != nil {
			return e
		}
		o.Bindings[o.server+"/"+p.Metadata.ID] = a[2]
		return o.result(o.save(), "Bound "+n+" to "+a[2])
	case "new":
		owner, name, ok := strings.Cut(n, "/")
		if !ok {
			owner, name = "community", n
		}
		if e := os.Mkdir(name, 0755); e != nil {
			return e
		}
		if e := os.MkdirAll(filepath.Join(name, "fixtures", "project"), 0755); e != nil {
			return e
		}
		manifest := fmt.Sprintf(`apiVersion: %s
kind: Extension
metadata:
  id: %s/%s
  name: %s
  description: Print the contents of example.txt
  version: 1.0.0
  license: Apache-2.0
compatibility: {core: '>=1.0.0 <2.0.0'}
detect: {files: [example.txt]}
environment:
  image: debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
actions:
  run:
    steps:
      - argv: [cat, example.txt]
`, model.API, owner, name, name)
		for file, data := range map[string]string{
			"offload-extension.yaml":       manifest,
			"LICENSE":                      offload.License,
			"README.md":                    "# " + name + "\n\nRun `offload run` from a directory containing `example.txt`.\n",
			"fixtures/project/example.txt": "Hello from Offload!\n",
			".gitignore":                   "*.key\n*.offload\n*.offload.sig\n",
		} {
			if e := os.WriteFile(filepath.Join(name, file), []byte(data), 0644); e != nil {
				return e
			}
		}
		if o.ui.Rich {
			o.ui.Success("Created " + owner + "/" + name + " in " + name + "/")
			o.ui.Notice("Edit offload-extension.yaml, README.md and fixtures/project, then run")
			fmt.Printf("    cd %s\n    offload extension install --dev .\n    offload extension publish --dry-run\n", name)
			return nil
		}
		fmt.Printf("Created %s/%s in %s/. Edit offload-extension.yaml, README.md and fixtures/project, then run:\n  cd %s\n  offload extension install --dev .\n  offload extension publish --dry-run\n", owner, name, name, name)
		return nil
	case "install":
		o.ui.Start("Checking extension", 0)
		return o.result(s.Install(n, o.dev, ""), "Installed "+n)
	case "update":
		before, err := s.Get(n)
		if err != nil {
			return err
		}
		o.ui.Start("Checking for updates", 0)
		if err = s.Manage(op, n); err != nil {
			return err
		}
		o.ui.Stop()
		if o.ui.Rich {
			after, err := s.Get(n)
			if err != nil {
				return err
			}
			if after.Digest == before.Digest && !after.Dev {
				o.ui.Success(n + " " + after.Version + " is up to date")
			} else {
				o.ui.Success("Updated " + n + "  " + before.Version + " → " + after.Version)
			}
		}
		return nil
	case "remove":
		return o.result(s.Manage(op, n), "Removed "+n)
	case "rollback":
		return o.result(s.Manage(op, n), "Restored "+n)
	case "info":
		r, e := s.Get(n)
		if e != nil {
			return e
		}
		if err := o.ui.Display(n, r); err != nil {
			return err
		}
		o.ui.UpdateHint(n, o.installed(s, []string{n})[n])
		return nil
	case "keygen":
		return o.result(extensions.Keygen(n), "Created signing key "+n)
	case "sign":
		return o.result(extensions.Sign(n, a[1]), "Signed "+a[1])
	case "pack", "validate", "test":
		p, e := extensions.Directory(n, op != "pack")
		if e != nil {
			return e
		}
		if op == "pack" {
			b, e := extensions.Pack(p)
			if e != nil {
				return e
			}
			return o.result(workspace.Atomic("extension.offload", b), "Created extension.offload")
		}
		if op == "test" {
			fixtures, _ := filepath.Glob(filepath.Join(n, "fixtures", "*"))
			if len(a) > 1 {
				fixtures = a[1:]
			}
			if len(fixtures) == 0 {
				return errors.New("provide a fixture directory")
			}
			for _, d := range fixtures {
				if e = testFixture(p, d, !o.ui.Rich); e != nil {
					return e
				}
				o.ui.Success("Passed  " + d)
			}
		}
		return o.ui.Display("Validated extension", p.Metadata)
	}
	return errors.New("unknown extension command")
}
func testFixture(p extensions.Package, dir string, verbose bool) error {
	r, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer r.Close()
	ok, e := p.Matches(r)
	if e != nil {
		return e
	}
	if !ok {
		return fmt.Errorf("did not detect %s", dir)
	}
	for act := range p.Actions {
		plan, _, e := p.Plan(r, act, nil, nil)
		if b, err := r.ReadFile("expected-error.txt"); err == nil {
			if e == nil || !strings.Contains(e.Error(), strings.TrimSpace(string(b))) {
				return fmt.Errorf("expected %q for %s", b, act)
			}
			continue
		}
		if e != nil {
			return e
		}
		if b, err := r.ReadFile(act + ".json"); err == nil && strings.TrimSpace(string(b)) != string(model.JSON(plan)) {
			return fmt.Errorf("snapshot mismatch: %s/%s", dir, act)
		}
		if verbose {
			fmt.Println(dir, act, string(model.JSON(plan)))
		}
	}
	return nil
}
func Main(args []string) (int, error) {
	o := new(options)
	code, err := o.run(args)
	if o.promptErr != nil {
		err = o.promptErr
	}
	if err != nil {
		err = o.ui.Failure(err)
		if code == 2 && o.help != nil && !o.ui.JSON {
			err = fmt.Errorf("%w\n\n%s", err, o.help())
		}
	}
	return code, err
}
func (o *options) run(args []string) (int, error) {
	dir, e := os.UserConfigDir()
	if e != nil {
		return 125, e
	}
	o.dir = dir + "/offload"
	o.inputs = map[string]string{}
	if d := os.Getenv("OFFLOAD_HOME"); d != "" {
		o.dir = d
	}
	o.Servers = map[string]string{}
	o.Bindings = map[string]string{}
	o.Trust = map[string]string{}
	if b, err := os.ReadFile(o.dir + "/config.json"); err == nil {
		if e = json.Unmarshal(b, &o.Config); e != nil {
			return 125, e
		}
	} else if !os.IsNotExist(err) {
		return 125, err
	}
	f := flag.NewFlagSet("offload", flag.ContinueOnError)
	discover := f.Bool("discover", false, "list commands and matching project actions as JSON")
	var presentation ui.Options
	f.StringVar(&presentation.Mode, "ui", "", "terminal output: auto, plain or rich")
	f.BoolVar(&presentation.NonInteractive, "non-interactive", false, "never prompt for input or permissions")
	f.BoolVar(&o.allVersions, "all-versions", false, "include older releases in extension search")
	f.BoolVar(&o.watch, "watch", false, "monitor jobs interactively")
	f.StringVar(&o.setupName, "name", "", "name for the new server")
	f.BoolVar(&o.dryRun, "dry-run", false, "preview extension release without publishing")
	f.BoolVar(&o.submit, "submit", false, "submit the published version to the catalog")
	f.StringVar(&o.server, "server", o.Default, "server name")
	f.StringVar(&o.image, "image", "", "worker or setup image")
	f.StringVar(&o.extension, "extension", "", "select extension")
	f.StringVar(&o.outputDir, "output-dir", ".", "artifact base directory")
	f.IntVar(&o.cpus, "cpus", 0, "CPU quota")
	f.StringVar(&o.memory, "memory", "", "memory in GiB")
	f.StringVar(&o.timeout, "timeout", "", "job timeout")
	f.BoolVar(&o.network, "network", false, "allow remote networking")
	f.BoolVar(&o.yes, "yes", false, "accept displayed permissions")
	f.BoolVar(&presentation.Quiet, "quiet", false, "suppress progress")
	f.BoolVar(&presentation.JSON, "json", false, "JSON events")
	f.BoolVar(&o.requireHostVersion, "require-host-version", false, "require the worker to use the exact client toolchain, without fallback")
	f.BoolVar(&o.reselectCompiler, "reselect-compiler", false, "ignore saved compiler selection for this build")
	f.BoolVar(&o.overwrite, "overwrite", false, "replace existing regular output files")
	f.BoolVar(&o.dev, "dev", false, "link local extension")
	f.BoolVar(&o.detach, "detach", false, "return on acceptance")
	f.BoolVar(&o.local, "local", false, "explicitly run a raw command locally")
	f.BoolVar(&o.noFetch, "no-fetch", false, "skip output download")
	f.BoolVar(&o.pty, "pty", false, "allocate a remote pseudo-terminal")
	f.Func("output", "output path or glob=directory/", func(v string) error { o.outputs = append(o.outputs, v); return nil })
	f.Func("input", "extension input key=value", func(v string) error {
		k, x, ok := strings.Cut(v, "=")
		if !ok {
			return errors.New("expected key=value")
		}
		o.inputs[k] = x
		return nil
	})
	resolveUI := func() (*ui.Renderer, error) {
		opts := presentation
		opts.StreamProgress = o.pty
		if opts.Mode == "" && !o.local {
			opts.Mode = os.Getenv("OFFLOAD_UI")
		}
		return ui.New(opts)
	}
	// Render a single contextual help screen after parsing, including errors.
	f.SetOutput(io.Discard)
	f.Usage = func() {}
	var flags, a, raw []string
	var help bool
	for i := 0; i < len(args); i++ {
		x := args[i]
		if x == "--" {
			raw = args[i+1:]
			break
		}
		if strings.HasPrefix(x, "-") {
			// Let presentation flags after --help configure the help view too.
			if x == "--help" || x == "-help" || x == "-h" || x == "--h" {
				help = true
				continue
			}
			flags = append(flags, x)
			v := f.Lookup(strings.TrimLeft(x, "-"))
			if v != nil && !isBoolean(v) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			a = append(a, x)
		}
	}
	parseErr := f.Parse(flags)
	o.ui, e = resolveUI()
	if e != nil {
		o.ui, _ = ui.New(ui.Options{JSON: presentation.JSON, Quiet: presentation.Quiet})
	}
	o.help = func() string {
		topic, rows, examples := commandHelp(a)
		return o.ui.Help(f, topic, rows, examples)
	}
	if e != nil {
		return 2, e
	}
	if parseErr != nil {
		return 2, parseErr
	}
	if help {
		fmt.Fprintln(os.Stderr, o.help())
		return 0, nil
	}
	defer o.ui.Stop()
	if *discover {
		if len(a) != 0 || len(raw) != 0 || o.local || o.watch || o.submit || o.dryRun || o.dev || o.allVersions || o.pty {
			return 2, errors.New("use offload --discover [--extension NAME] without a command")
		}
		return 0, o.discover()
	}
	if o.pty && o.detach {
		return 2, errors.New("--pty cannot be used with --detach")
	}
	if o.watch && (len(a) != 1 || a[0] != "jobs" || len(raw) > 0 || !o.ui.Interactive) {
		return 2, errors.New("--watch requires offload jobs in an interactive rich terminal")
	}
	if len(a) == 0 && len(raw) == 0 {
		fmt.Fprintln(os.Stderr, o.help())
		return 2, nil
	}
	if (o.dryRun || o.submit) && (len(a) < 2 || a[0] != "extension" || a[1] != "publish" || len(raw) > 0 || o.local) {
		return 2, errors.New("--dry-run and --submit are only valid for extension publish")
	}
	if e = o.validateArgs(a, raw); e != nil {
		return 2, e
	}
	if o.local {
		if len(a) != 0 || len(raw) == 0 {
			return 2, errors.New("--local requires an explicit command")
		}
		cmd := exec.Command(raw[0], raw[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if e = cmd.Run(); e != nil {
			if cmd.ProcessState == nil {
				return 125, e
			}
			return cmd.ProcessState.ExitCode(), nil
		}
		return 0, nil
	}
	if len(a) > 0 {
		switch a[0] {
		case "permissions":
			return 0, o.permissions(a[1:])
		case "setup", "server", "config", "extension", "init", "version":
			return 0, o.admin(a)
		}
	}
	if o.watch {
		id, err := o.ui.Watch(o.server, o.jobs)
		if err != nil || id == "" {
			return 0, err
		}
		a = []string{"logs", id}
	}
	return o.execute(a, raw)
}

func isBoolean(f *flag.Flag) bool {
	v, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && v.IsBoolFlag()
}
