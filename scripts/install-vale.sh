#!/usr/bin/env bash
# Installs a pinned Vale release into a directory (default bin/tools), checking the archive against the checksum pinned here, for `make verify-prose`.
set -euo pipefail

version=${1:?usage: install-vale.sh VERSION [DEST]}
dest=${2:-bin/tools}

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64) asset=Linux_64-bit sha=2ef171fe912ba94b3d0c41460920140484704c78d5fcb21207b7279938124252 ;;
  Linux/aarch64 | Linux/arm64) asset=Linux_arm64 sha=5c51964e2cdac552a960603a66f08a9bc117843761dbafc579aa701390bfe7f3 ;;
  Darwin/x86_64) asset=macOS_64-bit sha=5d4532d2b4c8afa52631c51b4609683a64f4eef6d5890db809cc0d3dc8d650f5 ;;
  Darwin/arm64) asset=macOS_arm64 sha=890a9d03d22e3552f5086f456f6f9e87dd4d50ffb77619a113fe3410c32be260 ;;
  *) echo "install-vale: no Vale build for $(uname -s)/$(uname -m); install Vale $version yourself and set VALE" >&2; exit 1 ;;
esac

# The checksums above belong to this version; a version bump updates both.
if [ "$version" != "3.32.0" ]; then
  echo "install-vale: checksums are pinned for 3.32.0, update them in $0 with the new version" >&2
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
