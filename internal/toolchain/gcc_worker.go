package toolchain

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

func compilerContainer(ctx context.Context, image, script string) *exec.Cmd {
	return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=64", "--memory=512m", "--cpus=1", "--entrypoint=/bin/sh", image, "-c", script, "probe", "g++")
}
func (gcc) Native(ctx context.Context, image string) (Identity, error) {
	b, err := compilerContainer(ctx, image, Probe).Output()
	if err != nil {
		return Identity{}, fmt.Errorf("cannot probe g++ in %s: %w", image, err)
	}
	return Parse(b)
}

// Deterministic Debian-style GCC SDK. The client must have an independently
// pinned archive digest before it can request or use this optional fallback.
func (gcc) Export(ctx context.Context, image string, w io.Writer) error {
	cmd := compilerContainer(ctx, image, `set -eu
target=$(g++ -dumpmachine)
major=$(g++ -dumpversion)
exec tar --sort=name --mtime=@0 --owner=0 --group=0 -czf - -C / usr/include usr/local/include "usr/bin/$target-g++-$major" "usr/bin/$target-gcc-$major" "usr/lib/gcc/$target/$major"`)
	cmd.Stdout = w
	return cmd.Run()
}

const acquireGCC = `set -eu
major=$1
export DEBIAN_FRONTEND=noninteractive
mkdir -p /tmp/packages
cd /tmp/packages
apt-get -o Acquire::Retries=1 -o Acquire::Languages=none -o APT::Sandbox::User=root update
set -- "gcc-$major" "g++-$major" "cpp-$major" "libgcc-$major-dev" "libstdc++-$major-dev" libc6-dev linux-libc-dev libstdc++6 libgcc-s1
# Newer Debian layouts split native compiler binaries into target packages.
target=$(dpkg-architecture -qDEB_HOST_GNU_TYPE 2>/dev/null || gcc -dumpmachine || true)
for tool in gcc g++ cpp; do
  package="$tool-$major-$target"
  if apt-cache show "$package" >/dev/null 2>&1; then set -- "$@" "$package"; fi
done
echo offload-download
apt-get -o APT::Sandbox::User=root download "$@"
echo offload-unpack
for deb in *.deb; do dpkg-deb --fsys-tarfile "$deb" | tar --no-same-owner -xf - -C /opt/offload-gcc; done
cd /opt/offload-gcc
mkdir -p bin
for name in gcc g++;do
  test -x "usr/bin/$name-$major"
  printf '#!/bin/sh\nexec /opt/offload-gcc/usr/bin/%s-%s -isysroot /opt/offload-gcc "$@"\n' "$name" "$major" >"bin/$name"
  chmod 755 "bin/$name"
done
`

func (gcc) Fetch(ctx context.Context, image, dir string, want Identity, progress func(string)) error {
	if !version.MatchString(want.Version) || !target.MatchString(want.Target) {
		return fmt.Errorf("invalid GCC identity")
	}
	major, _, _ := strings.Cut(want.Version, ".")
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--network=bridge", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=1g", "--cpus=1", "--user=0:0", "--mount", "type=bind,src="+dir+",dst=/opt/offload-gcc", "--entrypoint=/bin/sh", image, "-c", acquireGCC, "acquire", major)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		switch lines.Text() {
		case "offload-download":
			progress("Downloading GCC " + major + " packages on worker")
		case "offload-unpack":
			progress("Unpacking GCC " + major + " in worker cache")
		}
	}
	if lines.Err() != nil {
		out.Close()
	}
	if err = cmd.Wait(); err != nil {
		return err
	}
	return lines.Err()
}

func gccMount(dir string) string { return "type=bind,src=" + dir + ",dst=/opt/offload-gcc,readonly" }
func (gcc) ProbeCached(ctx context.Context, image, dir string) (Identity, error) {
	script := `export PATH=/opt/offload-gcc/bin:$PATH
set -eu
printf '#include <iostream>\nint main(){std::cout << __VERSION__;}\n' | g++ -x c++ - -o /tmp/check
/tmp/check >/dev/null
` + Probe
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=64", "--memory=512m", "--cpus=1", "--mount", gccMount(dir), "--entrypoint=/bin/sh", image, "-c", script, "probe", "g++")
	b, err := cmd.Output()
	if err != nil {
		return Identity{}, err
	}
	return Parse(b)
}

func (gcc) ExportSysroot(ctx context.Context, image string, w io.Writer) error {
	cmd := compilerContainer(ctx, image, `set -eu
cd /
target=$(g++ -dumpmachine)
major=$(g++ -dumpversion)
lib=usr/lib/$target
export LC_ALL=C
set --
if [ -d "usr/libexec/gcc/$target/$major" ]; then
  set -- "usr/libexec/gcc/$target/$major"
fi
if [ -d usr/lib/linux/uapi ]; then
  set -- "$@" usr/lib/linux/uapi
fi
exec tar --sort=name --mtime=@0 --owner=0 --group=0 -czf - usr/include usr/local/include "usr/bin/$target-g++-$major" "usr/bin/$target-gcc-$major" "usr/lib/gcc/$target/$major" "$lib"/*crt*.o "$lib"/libc.so* "$lib"/libc_nonshared.a "$lib"/libm.so* "$lib"/libmvec.so* "$lib"/libpthread* "$lib"/libdl.* "$lib"/librt.* "$lib"/libatomic.so* "$lib"/libstdc++.so* "$lib"/libgcc_s.so* "$lib"/ld-linux*.so* "$@"
`)
	cmd.Stdout = w
	return cmd.Run()
}
