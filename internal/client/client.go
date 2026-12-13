package client

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"

	"offload.dev/offload"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/wire"
	"offload.dev/offload/internal/workspace"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type Config struct {
	Servers                         map[string]string
	Bindings                        map[string]string
	Default, Image, Index, IndexKey string
	Trust                           map[string]string
}
type options struct {
	setupName      string
	dryRun, submit bool
	Config
	dir, server, image, extension, outputDir, memory, timeout             string
	cpus                                                                  int
	yes, quiet, jsonMode, network, overwrite, noFetch, detach, local, dev bool
	outputs, excludes                                                     []string
	inputs                                                                map[string]string
}

func (o *options) approve(s string) bool {
	if o.yes {
		return true
	}
	fmt.Fprintln(os.Stderr, s)
	fmt.Fprint(os.Stderr, "Type yes to confirm: ")
	b, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(b) == "yes"
}
func (o *options) store() extensions.Store {
	return extensions.Store{Dir: o.dir, Index: o.Index, Key: o.IndexKey, Approve: o.approve}
}
func (o *options) save() error { return workspace.Atomic(o.dir+"/config.json", model.JSON(o.Config)) }
func (o *options) info(e model.Event) {
	if o.jsonMode {
		fmt.Println(string(model.JSON(e)))
		return
	}
	if !o.quiet {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(e.Kind+" "+e.ID+" "+e.Text))
	}
}
func display(x any) error {
	b, e := json.MarshalIndent(x, "", "  ")
	if e == nil {
		fmt.Println(string(b))
	}
	return e
}

var targetRE = regexp.MustCompile("^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9_][a-zA-Z0-9_.-]*$")

func ssh(target, cmd string) (*exec.Cmd, error) {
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
	return exec.Command("ssh", append(a, dest, cmd)...), nil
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
	dest := o.Servers[o.server]
	if dest == "" {
		return nil, errors.New("configure a server with offload setup user@host")
	}
	cmd, e := ssh(dest, rootlessEnv+"docker exec -i offload-server offloadd bridge")
	if e != nil {
		return nil, e
	}
	cmd.Stderr = os.Stderr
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
		if len(a) != 2 {
			return errors.New("setup USER@HOST [--name NAME]")
		}
		return o.onboard(a[1], o.setupName)
	case "version":
		return display(map[string]any{"core": model.Version, "protocol": model.Protocol, "extensions": model.API})
	case "config":
		if len(a) == 1 || a[1] == "show" {
			return display(o.Config)
		}
		if len(a) != 4 || a[1] != "set" {
			return errors.New("config set image|index|index-key VALUE")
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
		return o.save()
	case "server":
		if len(a) == 2 && a[1] == "list" {
			return display(o.Servers)
		}
		if len(a) < 3 || !model.Name.MatchString(a[2]) {
			return errors.New("server add|default|setup|remove NAME [ssh://user@host]")
		}
		n := a[2]
		if a[1] == "add" && len(a) == 4 {
			if _, e := ssh(a[3], ""); e != nil {
				return e
			}
			o.Servers[n] = a[3]
			if o.Default == "" {
				o.Default = n
			}
			return o.save()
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
			return setup(dest, image, o.image == "")
		default:
			return errors.New("unknown server action")
		}
		return o.save()
	case "init":
		f, e := os.OpenFile("offload.yaml", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			return e
		}
		defer f.Close()
		_, e = f.WriteString("image: " + o.image + "\n")
		return e
	case "extension":
		return o.extensionCLI(a[1:])
	}
	return nil
}
func (o *options) extensionCLI(a []string) error {
	if len(a) == 0 {
		return errors.New("extension new|validate|test|pack|publish|install|list|info|search|update|remove|rollback|keygen|sign")
	}
	s := o.store()
	op := a[0]
	a = a[1:]
	if op == "publish" {
		if len(a) > 1 {
			return errors.New("extension publish [DIR] [--dry-run] [--submit]")
		}
		if len(a) == 0 {
			return o.publish(".")
		}
		return o.publish(a[0])
	}
	if op == "list" {
		return display(s.List())
	}
	if op == "search" {
		items, e := s.Catalog()
		if e != nil {
			return e
		}
		var found []extensions.Entry
		for _, it := range items {
			if len(a) == 0 || strings.Contains(strings.ToLower(it.Name+" "+it.Description), strings.ToLower(a[0])) {
				found = append(found, it)
			}
		}
		return display(found)
	}
	if len(a) < 1 {
		return errors.New("missing extension argument")
	}
	n := a[0]
	switch op {
	case "bind":
		if len(a) != 3 || !model.Image.MatchString(a[2]) || !regexp.MustCompile("(^|@)sha256:[a-f0-9]{64}$").MatchString(a[2]) {
			return errors.New("extension bind NAME IMMUTABLE_IMAGE")
		}
		p, e := s.Load(n)
		if e != nil {
			return e
		}
		o.Bindings[o.server+"/"+p.Metadata.ID] = a[2]
		return o.save()
	case "new":
		owner, name, ok := strings.Cut(n, "/")
		if !ok {
			owner, name = "community", n
		}
		if len(a) != 1 || !model.Name.MatchString(owner) || !model.Name.MatchString(name) {
			return errors.New("extension new [PUBLISHER/]NAME")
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
		fmt.Printf("Created %s/%s in %s/. Edit offload-extension.yaml, README.md and fixtures/project, then run:\n  cd %s\n  offload extension install --dev .\n  offload extension publish --dry-run\n", owner, name, name, name)
		return nil
	case "install":
		return s.Install(n, o.dev, "")
	case "update", "remove", "rollback":
		return s.Manage(op, n)
	case "info":
		r, e := s.Get(n)
		if e != nil {
			return e
		}
		return display(r)
	case "keygen":
		return extensions.Keygen(n)
	case "sign":
		if len(a) != 2 {
			return errors.New("sign PRIVATE_KEY FILE")
		}
		return extensions.Sign(n, a[1])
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
			return workspace.Atomic("extension.offload", b)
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
				if e = testFixture(p, d, true); e != nil {
					return e
				}
			}
		}
		return display(p.Metadata)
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
	dir, e := os.UserConfigDir()
	if e != nil {
		return 125, e
	}
	o := &options{dir: dir + "/offload", inputs: map[string]string{}}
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
	f.BoolVar(&o.quiet, "quiet", false, "suppress progress")
	f.BoolVar(&o.jsonMode, "json", false, "JSON events")
	f.BoolVar(&o.overwrite, "overwrite", false, "replace existing regular output files")
	f.BoolVar(&o.dev, "dev", false, "link local extension")
	f.BoolVar(&o.detach, "detach", false, "return on acceptance")
	f.BoolVar(&o.local, "local", false, "explicitly run a raw command locally")
	f.BoolVar(&o.noFetch, "no-fetch", false, "skip output download")
	f.Func("output", "output path or glob=directory/", func(v string) error { o.outputs = append(o.outputs, v); return nil })
	f.Func("input", "extension input key=value", func(v string) error {
		k, x, ok := strings.Cut(v, "=")
		if !ok {
			return errors.New("expected key=value")
		}
		o.inputs[k] = x
		return nil
	})
	f.Usage = func() {
		fmt.Fprintln(os.Stderr, "Offload · remote execution over SSH\n  offload setup user@host [--name NAME]\n  offload extension publish [--dry-run] [--submit]\n  offload [options] -- COMMAND [ARG...]\n  offload [options] [plan] ACTION\n  offload server | config | doctor | extension | init | jobs | logs | fetch | cancel | workspace | cache | version")
		f.PrintDefaults()
	}
	var flags, a, raw []string
	for i := 0; i < len(args); i++ {
		x := args[i]
		if x == "--" {
			raw = args[i+1:]
			break
		}
		if strings.HasPrefix(x, "-") {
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
	if e = f.Parse(flags); e == flag.ErrHelp {
		return 0, nil
	} else if e != nil {
		return 2, e
	}
	if len(a) == 0 && len(raw) == 0 {
		f.Usage()
		return 2, nil
	}
	if (o.dryRun || o.submit) && (len(a) < 2 || a[0] != "extension" || a[1] != "publish" || len(raw) > 0 || o.local) {
		return 2, errors.New("--dry-run and --submit are only valid for extension publish")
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
		case "setup", "server", "config", "extension", "init", "version":
			return 0, o.admin(a)
		}
	}
	return o.execute(a, raw)
}

func isBoolean(f *flag.Flag) bool {
	v, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && v.IsBoolFlag()
}
