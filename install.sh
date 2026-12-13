#!/usr/bin/env bash
# Offload bootstrap. Run this script as the account that will use the CLI.
set -euo pipefail
main() (
  set -euo pipefail
  version=v1.0.0-beta.2
  base="https://github.com/AgentKosticka/Offload/releases/download/$version"
  bin=${OFFLOAD_BIN_DIR:-"$HOME/.local/bin"}
  [[ $(uname -s) == Linux ]] || { echo "Offload requires Linux." >&2; exit 1; }
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "Unsupported CPU architecture." >&2; exit 1 ;;
  esac
  for tool in curl openssl tar sha256sum sed awk; do
    command -v "$tool" >/dev/null || { echo "Install $tool and retry." >&2; exit 1; }
  done
  mkdir -p "$bin"
  bin=$(cd "$bin" && pwd -P)
  tmp=$(mktemp -d "$bin/.offload-install.XXXXXXXX")
  trap 'rm -r -- "$tmp"' EXIT
  cd "$tmp"
  bundle="offload-$arch.tar.gz"
  for file in SHA256SUMS SHA256SUMS.sig "$bundle"; do
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "$base/$file" -o "$file"
  done
  # The bootstrap pins the release verification key, independent of the assets.
  pub=bafb38ade47c35a62ab3057014b033eccdf942552a7033e6b712da6392cca1f2
  sig=$(cat SHA256SUMS.sig)
  [[ $sig =~ ^[0-9a-f]{128}$ ]] || { echo "Invalid release signature." >&2; exit 1; }
  printf '%b' "$(sed 's/../\\x&/g' <<< "302a300506032b6570032100$pub")" >publisher.der
  printf '%b' "$(sed 's/../\\x&/g' <<< "$sig")" >signature
  openssl pkeyutl -verify -pubin -inkey publisher.der -keyform DER -rawin -in SHA256SUMS -sigfile signature
  awk -v file="$bundle" '$2==file {print $1 "  " file; n++} END {exit n!=1}' SHA256SUMS | sha256sum -c -
  files=(offloadd-linux-amd64 offloadd-linux-arm64 offload)
  tar -xzf "$bundle" --no-same-owner -- "${files[@]}"
  for file in "${files[@]}"; do
    [[ -f $file && ! -L $file ]] || exit 1
    chmod 755 "$file"
  done
  for file in "${files[@]}"; do mv -fT -- "$file" "$bin/$file"; done
  printf 'Offload %s installed in %s\n' "$version" "$bin"
  case ":$PATH:" in
    *":$bin:"*) ;;
    *) printf 'For this shell run: export PATH=%q:$PATH\n' "$bin";;
  esac
  if [[ $# -gt 0 ]]; then
    cd "$HOME"
    "$bin/offload" setup "$@" </dev/tty
  else
    printf 'Next: %q setup user@host\n' "$bin/offload"
  fi
)
main "$@"
