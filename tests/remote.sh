#!/usr/bin/env bash
# Requires a configured test server. Creates an isolated disposable project.
set -euo pipefail
cli=$(realpath "$1")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
image=debian:bookworm-slim
printf 'fresh\n' >input
"$cli" --image "$image" --output result -- cp input result
cmp input result
"$cli" --image "$image" --output result -- cp input result
printf 'manual\n' >result
if "$cli" --image "$image" --output result -- cp input result; then exit 1; fi
grep -qx manual result
if "$cli" --image "$image" -- sh -c 'exit 17'; then exit 1; else test $? -eq 17; fi
id=$("$cli" --quiet --detach --image "$image" -- sleep 60)
"$cli" cancel "$id"
if "$cli" logs "$id"; then exit 1; else test $? -eq 130; fi
