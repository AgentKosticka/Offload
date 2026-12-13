#!/usr/bin/env bash
set -euo pipefail
export CGO_ENABLED=0
mkdir -p dist
for arch in amd64 arm64; do
  for program in offload offloadd; do
    GOARCH=$arch GOOS=linux go build -p 3 -buildvcs=false -trimpath -ldflags="-s -w" -o "dist/$program-linux-$arch" "./cmd/$program"
  done
done
python3 scripts/sbom.py >dist/offload.cdx.json
for arch in amd64 arm64; do
  tar -C dist --sort=name --owner=0 --group=0 --mtime=@0 --transform="s/^offload-linux-$arch$/offload/" -czf "dist/offload-$arch.tar.gz" "offload-linux-$arch" offloadd-linux-{amd64,arm64}
done
(cd dist; sha256sum offload*-linux-* *.tar.gz offload.cdx.json > SHA256SUMS)
if [[ -n "${OFFLOAD_SIGNING_KEY:-}" ]]; then
  "dist/offload-linux-$(go env GOHOSTARCH)" extension sign "$OFFLOAD_SIGNING_KEY" dist/SHA256SUMS
fi
