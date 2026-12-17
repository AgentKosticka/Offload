package toolchain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type gcc struct{}

func (gcc) Name() string { return "GCC" }

// Run the same probe in the image and against the actual local driver. Include
// the vendor banner (minus argv[0]) and preprocessed standard header content.
const Probe = `set -eu
cxx=$1
"$cxx" -dumpfullversion
"$cxx" -dumpmachine
headers=$(printf '#include <cstdlib>\n#include <vector>\n#include <filesystem>\n#include <stdint.h>\n' | "$cxx" -std=c++17 -x c++ -E -P -)
{ "$cxx" --version | head -1 | cut -d' ' -f2-; printf '%s' "$headers"; } | sha256sum | cut -d' ' -f1
`

var version = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}$`)
var target = regexp.MustCompile(`^[a-zA-Z0-9_]+(-[a-zA-Z0-9_]+)+$`)

func Parse(b []byte) (Identity, error) {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 3 || !version.MatchString(lines[0]) || !target.MatchString(lines[1]) || !Digest.MatchString(lines[2]) {
		return Identity{}, fmt.Errorf("invalid GCC probe response")
	}
	return Identity{lines[0], lines[1], lines[2]}, nil
}

func (gcc) Local(dir string) (Identity, error) {
	driver := "g++"
	if dir != "" {
		driver = filepath.Join(dir, "bin", "g++")
	}
	return probeGCC(driver)
}

// Probe outside the checkout. Never execute a compiler path read from a
// project, an approval record or a worker response.
func probeGCC(driver string) (Identity, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", Probe, "probe", driver)
	cmd.Dir = "/"
	b, err := cmd.Output()
	if err != nil {
		return Identity{}, fmt.Errorf("cannot probe %s: %w", driver, err)
	}
	return Parse(b)
}

func (gcc) PrepareLocal(stage string, want Identity) error {
	if !version.MatchString(want.Version) || !target.MatchString(want.Target) {
		return errors.New("invalid GCC identity")
	}
	var err error
	sdk := stage + "/sdk"
	if err = os.MkdirAll(sdk+"/bin", 0700); err != nil {
		return err
	}
	unpack := exec.Command("tar", "--no-same-owner", "-xzf", stage+"/gcc.tar.gz", "-C", sdk)
	unpack.Env = []string{"PATH=/usr/bin:/bin"}
	if err = unpack.Run(); err != nil {
		return fmt.Errorf("extract GCC: %w", err)
	}
	libdir := sdk + "/usr/lib/" + want.Target
	flags := `-isysroot "$root"`
	if _, err := os.Stat(libdir + "/libc.so.6"); err == nil {
		// Debian's libc linker script uses absolute /lib and /lib64 paths.
		// Resolve both below the private SDK. Never change the process loader.
		if err = os.Symlink("usr/lib", sdk+"/lib"); err != nil {
			return err
		}
		if err = os.Symlink("usr/lib/"+want.Target, sdk+"/lib64"); err != nil {
			return err
		}
		flags = `--sysroot="$root" -B"$root/usr/lib/` + want.Target + `/"`
	} else {
		runtime, err := exec.Command("g++", "-print-file-name=libstdc++.so.6").Output()
		lib := strings.TrimSpace(string(runtime))
		if err != nil || !filepath.IsAbs(lib) {
			return errors.New("no host libstdc++ runtime")
		}

		if err = os.MkdirAll(libdir, 0700); err != nil {
			return err
		}
		if err = os.Symlink(lib, libdir+"/libstdc++.so.6"); err != nil {
			return err
		}
	}
	major, _, _ := strings.Cut(want.Version, ".")
	for _, prog := range []string{"gcc", "g++"} {
		driver := fmt.Sprintf(`#!/bin/sh
root=$(dirname "$0")/..
exec "$root/usr/bin/%s-%s-%s" %s "$@"
`, want.Target, prog, major, flags)
		if err = os.WriteFile(sdk+"/bin/"+prog, []byte(driver), 0700); err != nil {
			return err
		}
		if err = os.Symlink(prog, sdk+"/bin/"+prog+"-"+major); err != nil {
			return err
		}
	}
	actual, err := probeGCC(sdk + "/bin/g++")
	if err != nil {
		return err
	}
	if actual != want {
		return fmt.Errorf("extracted GCC %s does not reproduce worker GCC %s and headers", actual.Version, want.Version)
	}
	check := exec.Command(sdk+"/bin/g++", "-x", "c++", "-", "-o", stage+"/check")
	check.Dir = stage
	check.Stdin = strings.NewReader("#include <iostream>\nint main(){std::cout << __VERSION__;}\n")
	if err = check.Run(); err != nil {
		return fmt.Errorf("worker GCC cannot compile and link on this client: %w", err)
	}
	return nil
}
