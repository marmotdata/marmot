#!/usr/bin/env bash
# Rebuilds data/llms.txt and data/llms-full.txt from the docs site in web/docs and records in data/SOURCE the commit that last changed it. The server embeds the three files, so a running instance never fetches the docs. Needs pnpm and the network.
#
#   make docs-llms
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
out=internal/core/marmotdocs/data

# SOURCE names a commit, so what is built has to be what that commit holds.
if [ -n "$(git status --porcelain -- web/docs)" ]; then
  echo "refresh.sh: web/docs has uncommitted changes, commit them first" >&2
  exit 1
fi
commit="$(git log -1 --format=%H -- web/docs)"

build="$(mktemp -d)"
trap 'rm -rf "$build"' EXIT
(
  cd web/docs
  pnpm install --frozen-lockfile
  pnpm build --out-dir "$build"
)
# Both files are checked before either is replaced, so a build that wrote only one leaves the old pair.
for f in llms.txt llms-full.txt; do
  [ -s "$build/$f" ] || { echo "refresh.sh: the docs build wrote no $f" >&2; exit 1; }
done
mkdir -p "$out"
cp "$build/llms.txt" "$build/llms-full.txt" "$out/"
echo "$commit" > "$out/SOURCE"
echo "Bundled docs rebuilt from $commit."
