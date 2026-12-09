#!/usr/bin/env bash
# Installs a pinned Vale release into a directory (default bin/tools), checking the archive against the checksum pinned here, for `make verify-prose`.
set -euo pipefail

version=${1:?usage: install-vale.sh VERSION [DEST]}
dest=${2:-bin/tools}

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64) asset=Linux_64-bit sha=068954ad869ebec24b8dec6ebcd1cbb1fd5f5a83e966a35baedfae8b2cdc093a ;;
  Linux/aarch64 | Linux/arm64) asset=Linux_arm64 sha=af0ca36ec6133ba20093295591e43ed2823b2632520d1f3811293aa4cbe758f2 ;;
  Darwin/x86_64) asset=macOS_64-bit sha=4a59f52678b4e6bd55846fb6c22371ed531a274a614ea8e4d51a365c365b563e ;;
  Darwin/arm64) asset=macOS_arm64 sha=b5362c16d2c95db9d773078b957f5bd59cef27d05dac34c5248a93fed130e9f1 ;;
  *) echo "install-vale: no Vale build for $(uname -s)/$(uname -m); install Vale $version yourself and set VALE" >&2; exit 1 ;;
esac

# The checksums above belong to this version; a version bump updates both.
if [ "$version" != "3.28.1" ]; then
  echo "install-vale: checksums are pinned for 3.28.1, update them in $0 with the new version" >&2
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
