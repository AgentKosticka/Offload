#!/usr/bin/env bash
set -euo pipefail
cli=$(realpath "$1")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export OFFLOAD_HOME="$tmp/state"
"$cli" extension new sample
cd sample
printf 'MIT\n' >LICENSE
mkdir -p fixtures/project
touch fixtures/project/example.txt
"$cli" extension test .
"$cli" extension pack .
"$cli" extension install --yes ./extension.offload
cd fixtures/project
"$cli" plan run | grep -q example.txt
"$cli" extension list | grep -q sample
"$cli" extension remove sample
