#!/bin/sh
# Builds the downloads for a release into dist/.
# Usage: packaging/build.sh 1.2.3
set -eu
version=${1:?usage: packaging/build.sh VERSION}
cd "$(dirname "$0")/.."
rm -rf dist
mkdir dist

# The licenses of the dependencies ask for their text to come with the binary.
licenses=dist/THIRD-PARTY-LICENSES
{
  printf '===== Go standard library =====\n\n'
  cat "$(go env GOROOT)/LICENSE"
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch go list -deps \
      -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' .
  done | sort -u | while read -r path ver dir; do
    printf '\n===== %s %s =====\n\n' "$path" "$ver"
    found=
    for f in "$dir"/LICENSE* "$dir"/COPYING* "$dir"/NOTICE*; do
      [ -f "$f" ] || continue
      cat "$f"
      found=1
    done
    [ -n "$found" ] || { echo "no license file in $path" >&2; exit 1; }
  done
} > "$licenses"

for arch in amd64 arm64; do
  name=azulejo-linux-$arch
  mkdir "dist/$name"
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch \
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o "dist/$name/azulejo" .
  cp packaging/azulejo.service packaging/azulejo.env LICENSE "$licenses" "dist/$name/"
  tar -C dist --owner=0 --group=0 --numeric-owner -czf "dist/$name.tar.gz" "$name"
  rm -r "dist/$name"
done
rm "$licenses"
cd dist
sha256sum ./*.tar.gz | sed 's# \./# #' > SHA256SUMS
cat SHA256SUMS
