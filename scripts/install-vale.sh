#!/usr/bin/env bash
# Installs a pinned Vale release into a directory (default bin/tools), checking the archive against the checksum pinned here, for `make verify-prose`.
set -euo pipefail

version=${1:?usage: install-vale.sh VERSION [DEST]}
dest=${2:-bin/tools}

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64) asset=Linux_64-bit sha=ef04b950da574cc8eda6bc51293e49efae84026a6a8df7928a7f8ca0333af706 ;;
  Linux/aarch64 | Linux/arm64) asset=Linux_arm64 sha=d2f15f127f6d495267775ca8ae86911adedff5f55792d53711470132ed933e69 ;;
  Darwin/x86_64) asset=macOS_64-bit sha=a04a27ebb579c58e6d33e283ad56a85bd01d695c2e1d5b8aa0c2b1594505ecb5 ;;
  Darwin/arm64) asset=macOS_arm64 sha=a233d15282f7853ec3ffe6803ba6343e9c1278446e899a755cc4b01fe44b017e ;;
  *) echo "install-vale: no Vale build for $(uname -s)/$(uname -m); install Vale $version yourself and set VALE" >&2; exit 1 ;;
esac

# The checksums above belong to this version; a version bump updates both.
if [ "$version" != "3.33.2" ]; then
  echo "install-vale: checksums are pinned for 3.33.2, update them in $0 with the new version" >&2
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
archive="vale_${version}_${asset}.tar.gz"
curl -sSfL -o "$tmp/$archive" "https://github.com/errata-ai/vale/releases/download/v${version}/${archive}"

if command -v sha256sum >/dev/null; then
  got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
fi
if [ "$got" != "$sha" ]; then
  echo "install-vale: checksum mismatch for $archive: got $got, want $sha" >&2
  exit 1
fi

tar -xzf "$tmp/$archive" -C "$tmp" vale
mkdir -p "$dest"
mv "$tmp/vale" "$dest/vale-$version"
echo "install-vale: installed $dest/vale-$version"
