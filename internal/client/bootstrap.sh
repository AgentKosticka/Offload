# Executed over SSH as the selected user, only after confirmation.
set -euo pipefail
die() { echo "offload: $*" >&2; exit 1; }
[[ $(id -u) != 0 ]] || die 'Use a non-root SSH account. Example: offload setup builder@host'
[[ -n ${XDG_RUNTIME_DIR:-} && -d /run/systemd/system && -f /sys/fs/cgroup/cgroup.controllers ]] ||
  die 'Requires an SSH login with systemd, a user session and cgroup v2.'
case "$(uname -m)" in
  x86_64)
    platform=x86_64; arch=amd64
    engine=6813af07af22b513006ef8c5a06ce9de8e19342274fdd300999ebd11ef5501d9
    extras=6d5c1ca19b94d47a7fe07af0156fb1a228728880d2a45baaa013afa39bf2d200
    compose=cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359
    buildx=903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4 ;;
  aarch64)
    platform=aarch64; arch=arm64
    engine=99b00c61e432feedd1c723fb95c9d8b639e7d46948d527346764f467611d205f
    extras=9cdadfde2a77c27308ed06d0b610e9ddaf8b21449cb38f99f674020de91fc932
    compose=e169103deb35aa6633a78eca0a2a0658275d573dd689a33c839c71badfa00cce
    buildx=05c88e0f9152825e609a1cdb391faf14d5f94d23d071eaecb87bae69d98da8b8 ;;
  *) die 'Unsupported server CPU' ;;
esac
export PATH="$HOME/.local/share/offload-tools/bin:$PATH:/usr/sbin:/sbin"
export DOCKER_HOST="unix://$XDG_RUNTIME_DIR/docker.sock"
unset DOCKER_CONTEXT
ready() {
  docker info --format '{{.SecurityOptions}} {{.CgroupVersion}} {{.CgroupDriver}}' 2>/dev/null | grep -q 'rootless.*2 systemd' &&
  docker compose version >/dev/null 2>&1 && docker buildx version >/dev/null 2>&1
}
if ! ready; then
  sudo_run() {
    command -v sudo >/dev/null || die "Ask an administrator to run: $*"
    sudo "$@"
  }
  if ! command -v curl >/dev/null || ! command -v newuidmap >/dev/null ||
     ! command -v newgidmap >/dev/null || ! command -v iptables >/dev/null ||
     [[ ! -e /etc/ssl/certs/ca-certificates.crt ]]; then
    command -v apt-get >/dev/null || die 'Install curl, CA certificates, uidmap, iptables and rootless Docker, then retry.'
    sudo_run apt-get update
    sudo_run apt-get install -y --no-install-recommends curl ca-certificates uidmap slirp4netns dbus-user-session iptables
  fi
  for f in /etc/subuid /etc/subgid; do
    awk -F: -v u="$(id -un)" -v i="$(id -u)" '($1==u || $1==i) && $3>=65536 {ok=1} END{exit !ok}' "$f" ||
      die "Ask the administrator to allocate 65536 unique subordinate IDs in $f for $(id -un)."
  done
  tmp=$(mktemp -d)
  trap 'rm -r -- "$tmp"' EXIT
  download() {
    echo "Downloading $1"
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "$1" -o "$tmp/blob"
    printf '%s  %s\n' "$2" "$tmp/blob" | sha256sum -c -
  }
  if ! docker info >/dev/null 2>&1; then
    if [[ $(loginctl show-user "$(id -un)" -p Linger --value) != yes ]]; then
      sudo_run loginctl enable-linger "$(id -un)"
    fi
    if ! command -v dockerd-rootless-setuptool.sh >/dev/null; then
      tools="$HOME/.local/share/offload-tools/bin"
      mkdir -p "$tools"
      for item in docker docker-rootless-extras; do
        digest=$engine
        if [[ $item == docker-rootless-extras ]]; then digest=$extras; fi
        download "https://download.docker.com/linux/static/stable/$platform/$item-29.10.2.tgz" "$digest"
        tar -xzf "$tmp/blob" -C "$tools" --strip-components=1 --no-same-owner
      done
    fi
    env -u DOCKER_HOST dockerd-rootless-setuptool.sh install ||
      die 'Rootless setup failed. Inspect the preceding user namespace or AppArmor diagnostic and retry.'
    systemctl --user enable --now docker
  fi
  plugins="$HOME/.docker/cli-plugins"
  mkdir -p "$plugins"
  if ! docker compose version >/dev/null 2>&1; then
    download "https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-linux-$platform" "$compose"
    install -m755 "$tmp/blob" "$plugins/docker-compose"
  fi
  if ! docker buildx version >/dev/null 2>&1; then
    download "https://github.com/docker/buildx/releases/download/v0.39.1/buildx-v0.39.1.linux-$arch" "$buildx"
    install -m755 "$tmp/blob" "$plugins/docker-buildx"
  fi
fi
ready || die 'Rootless Docker with systemd cgroups v2, Compose and Buildx required.'
controllers="/sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers"
if [[ -f $controllers ]]; then
  for ctrl in cpu memory pids; do
    grep -qw "$ctrl" "$controllers" || die "Delegate $ctrl to user@$(id -u).service in systemd before retrying. See the Offload operations guide."
  done
fi
echo 'Rootless Docker and Compose ready.'
