#!/usr/bin/env bash
# Empaquette une version publiée : dist/preview-linux-{arm64,amd64}.tar.gz et
# dist/SHA256SUMS. Lancé par .github/workflows/release.yml, ou à la main pour
# tester l'installation (install.sh avec PREVIEW_ARCHIVE et PREVIEW_SUMS).
#
#   deploy/release.sh v0.1.0 [dossier de sortie]
set -euo pipefail
version=${1:?version attendue, ex. v0.1.0}
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "version invalide : $version" >&2; exit 1; }
cd "$(dirname "$(readlink -f "$0")")/.."
out=$(mkdir -p "${2:-dist}" && cd "${2:-dist}" && pwd)
build=$(mktemp -d)
trap 'rm -rf -- "$build"' EXIT
for arch in arm64 amd64; do
  root=$build/$arch/preview
  mkdir -p "$root/bin"
  for cmd in preview preview-access; do
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags='-s -w' -o "$root/bin/$cmd" "./cmd/$cmd"
  done
  # deploy/xterm sert à mettre à jour xterm.js, déjà embarqué dans le binaire.
  mkdir "$root/deploy"
  cp deploy/install.sh "$root/deploy/"
  cp -r deploy/playwright "$root/deploy/"
  cp -r integrations README.md SPEC.md "$root/"
  echo "$version" > "$root/VERSION"
  tar -C "$build/$arch" --owner=0 --group=0 --numeric-owner --sort=name --mtime=@0 -czf "$out/preview-linux-$arch.tar.gz" preview
done
(cd "$out" && sha256sum preview-linux-*.tar.gz > SHA256SUMS && cat SHA256SUMS)
