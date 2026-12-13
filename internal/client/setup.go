package client

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"offload.dev/offload/deploy/docker"
	"os"
	"path/filepath"
	"strings"
)

// Build on the target using the signed distribution's sibling server binary.
// No Go compiler, Docker SDK or exposed TCP listener is required on the client.
func setup(dest, image string, build bool) error {
	files := map[string][]byte{"compose.yaml.new": []byte(strings.ReplaceAll(docker.Compose, "offload-server:local", image))}
	command := "set -eu; docker compose version; docker info --format '{{.SecurityOptions}}' | grep -q rootless; test -S \"$XDG_RUNTIME_DIR/docker.sock\"; umask 077; mkdir -p ~/offload ~/.local/share/offload; cd ~/offload; tar xzf -; docker compose -f compose.yaml.new config -q; "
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
		command += "docker build -t offload-server:local .; "
	}
	command += "mv compose.yaml.new compose.yaml; docker compose up -d; sleep 2; docker exec offload-server test -S /tmp/offload.sock"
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
