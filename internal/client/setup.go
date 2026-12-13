package client

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"offload.dev/offload/deploy/docker"
	"offload.dev/offload/internal/model"
	"os"
	"path/filepath"
	"strings"
)

// Build on the target using the signed distribution's sibling server binary.
// No Go compiler, Docker SDK or exposed TCP listener is required on the client.
func setup(dest, image string, build bool) error {
	files := map[string][]byte{"compose.yaml.new": []byte(strings.ReplaceAll(docker.Compose, "offload-server:local", image))}
	command := rootlessEnv + "set -eu; docker compose version; docker info --format '{{.SecurityOptions}}' | grep -q rootless; test -S \"$XDG_RUNTIME_DIR/docker.sock\"; umask 077; mkdir -p ~/offload ~/.local/share/offload; cd ~/offload; if docker ps --format '{{.Names}}' | grep -Eq '^offload-[a-f0-9]{24}$'; then echo 'Active Offload job. Retry after completion.' >&2; exit 1; fi; tar xzf -; docker compose -f compose.yaml.new config -q; "
	if build {
		exe, e := os.Executable()
		if e != nil {
			return e
		}
		files["Dockerfile"] = []byte(docker.Dockerfile)
		check, e := ssh(dest, "uname -m")
		if e != nil {
			return e
		}
		b, e := check.Output()
		if e != nil {
			return e
		}
		arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[strings.TrimSpace(string(b))]
		if arch == "" {
			return fmt.Errorf("unsupported server architecture %q", b)
		}
		dir := filepath.Dir(exe)
		bin, e := os.ReadFile(filepath.Join(dir, "offloadd-linux-"+arch))
		if os.IsNotExist(e) {
			bin, e = os.ReadFile(filepath.Join(dir, "offloadd"))
		}
		if e != nil {
			return fmt.Errorf("place offloadd-linux-%s next to the CLI or pass --image: %w", arch, e)
		}
		files["offloadd"] = bin
		command += "tar cf - Dockerfile offloadd | docker build -t offload-server:local -; "
	}
	command += "mv compose.yaml.new compose.yaml; docker compose up -d; for n in 1 2 3 4 5 6 7 8 9 10; do if docker exec offload-server test -S /tmp/offload.sock 2>/dev/null; then exit 0; fi; sleep 1; done; docker logs --tail 8 offload-server; exit 1"
	cmd, e := ssh(dest, command)
	if e != nil {
		return e
	}
	var data bytes.Buffer
	gzipOut := gzip.NewWriter(&data)
	writer := tar.NewWriter(gzipOut)
	for name, b := range files {
		if e = writer.WriteHeader(&tar.Header{Name: name, Mode: 0700, Size: int64(len(b))}); e != nil {
			return e
		}
		if _, e = writer.Write(b); e != nil {
			return e
		}
	}
	if e = writer.Close(); e != nil {
		return e
	}
	if e = gzipOut.Close(); e != nil {
		return e
	}
	cmd.Stdin = &data
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

//go:embed bootstrap.sh
var bootstrapScript string

const rootlessEnv = `export PATH="$HOME/.local/share/offload-tools/bin:$PATH"; unset DOCKER_CONTEXT; export DOCKER_HOST="unix://${XDG_RUNTIME_DIR:?No systemd login session}/docker.sock"; `

func (o *options) onboard(target, name string, makeDefault bool) error {
	if _, e := ssh(target, "true"); e != nil {
		return e
	}
	if name == "" {
		name = strings.TrimPrefix(target, "ssh://")
		if i := strings.LastIndexByte(name, '@'); i >= 0 {
			name = name[i+1:]
		}
		name, _, _ = strings.Cut(name, ":")
	}
	if !model.Name.MatchString(name) {
		return fmt.Errorf("provide a valid --name for this server")
	}
	if old := o.Servers[name]; old != "" && strings.TrimPrefix(old, "ssh://") != strings.TrimPrefix(target, "ssh://") {
		return fmt.Errorf("server %q already points elsewhere, choose --name", name)
	}
	image := o.image
	if image == "" {
		image = "offload-server:local"
	}
	if !model.Image.MatchString(image) {
		return fmt.Errorf("invalid image")
	}
	review := fmt.Sprintf("Set up %q at %s and make it the default?\nChecks rootless Docker. If needed, installs user-local Docker tools and uses sudo for apt prerequisites and login lingering. Deploys %s under ~/offload.", name, target, image)
	if o.ui.Interactive {
		review = o.ui.SetupReview(name, target, image, makeDefault)
	}
	if !o.approve(review) {
		return fmt.Errorf("declined")
	}
	script := "bash -c '" + strings.ReplaceAll(bootstrapScript, "'", "'\\''") + "'"
	check, e := ssh(target, script)
	if e != nil {
		return e
	}
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 && !o.yes && !o.ui.NonInteractive {
		for i, arg := range check.Args {
			switch arg {
			case "-T":
				check.Args[i] = "-tt"
			case "BatchMode=yes":
				check.Args[i] = "BatchMode=no"
			case "StrictHostKeyChecking=yes":
				check.Args[i] = "StrictHostKeyChecking=ask"
			}
		}
		check.Stdin = os.Stdin
	}
	check.Stdout = os.Stderr
	check.Stderr = os.Stderr
	o.ui.Header("Setting up " + name)
	ready := o.ui.Stage("SSH and rootless Docker prerequisites")
	if e = check.Run(); e != nil {
		return fmt.Errorf("prerequisite check failed. Verify key-based SSH to %s, then retry: %w", target, e)
	}
	ready()
	deployed := o.ui.Stage("Deploy server")
	if e = setup(target, image, o.image == ""); e != nil {
		return fmt.Errorf("server deployment failed: %w", e)
	}
	deployed()
	o.server = name
	o.Servers[name] = target
	o.ui.Start("Verifying connection", 0)
	s, e := o.connect()
	o.ui.Stop()
	if e != nil {
		return e
	}
	defer s.close()
	if makeDefault {
		o.Default = name
	}
	if e = o.save(); e != nil {
		return e
	}
	if o.ui.Rich {
		o.ui.Success("Connected to " + name + " and saved configuration")
		o.ui.Notice("Next  ·  offload extension search")
	} else {
		fmt.Fprintf(os.Stderr, "Connected to %s. Try offload extension search or offload --image debian:bookworm-slim -- uname -m\n", name)
	}
	return o.ui.Doctor(name, s.hello.Data)
}
