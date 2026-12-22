#!/usr/bin/env bash
set -euo pipefail
tag="${1:?Supply vX.Y.Z}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
mkdir -p dist
work="$(mktemp -d)"
export CGO_ENABLED=0
mkdir "$work/docker"
cp packaging/Dockerfile compose.yaml LICENSE README.md "$work/docker/"
cp /etc/ssl/certs/ca-certificates.crt "$work/docker/"
for target in windows-amd64 linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  export GOOS="${target%-*}" GOARCH="${target#*-}"
  name=wblite
  if [[ "$GOOS" == windows ]]; then name=wblite.exe; fi
  go build -trimpath -ldflags="-s -w -X main.version=$tag" -o "$work/$name" ./cmd/lite
  if [[ "$GOOS" == linux ]]; then cp "$work/$name" "$work/docker/wblite-$GOARCH"; fi
  zip -jq "dist/wblite-$target.zip" "$work/$name" README.md LICENSE
done
zip -jq dist/wblite-docker.zip "$work/docker/"*
(cd dist && sha256sum *.zip > SHA256SUMS)
