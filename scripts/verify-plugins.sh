#!/usr/bin/env bash
# Builds, vets and tests plugins on their own with GOWORK=off, as CI does (R-PLUGIN-4), then asks each one what Marmot needs of it.
# Usage: scripts/verify-plugins.sh [name...]   every plugin if none is named
# JOBS is how many to check side by side. Marmot's own two tests are compiled once, not once for each plugin.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
export GOWORK=off

if [ $# -eq 0 ]; then
	for mod in plugins/*/go.mod; do set -- "$@" "$(basename "$(dirname "$mod")")"; done
fi
for p in "$@"; do
  [ -f "plugins/$p/go.mod" ] || { echo "There is no plugin called $p under plugins/"; exit 1; }
done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export tmp root=$PWD
go test ./internal/plugin/install -run TestDeclarations || exit 1
go test -c -o "$tmp/install.test" ./internal/plugin/install || exit 1
go test -c -o "$tmp/runs.test" ./internal/core/runs || exit 1

check() {
  local p=$1 from=$EPOCHREALTIME
  export MARMOT_TEST_PLUGINS=$p
  if (
    set -e
    cd "$root/plugins/$p"
    go build ./...
    go vet ./...
    go test ./...
    cd "$root/internal/plugin/install"
    "$tmp/install.test" -test.timeout 10m -test.run TestToolsAnswerEveryOrigin
    [ -f "$root/plugins/$p/$p/restricted_later_test.go" ] || exit 0
    if [ -z "${MARMOT_TEST_POSTGRES_DSN:-}" ]; then
      touch "$tmp/$p.skipped"
      exit 0
    fi
    cd "$root/internal/core/runs"
    "$tmp/runs.test" -test.timeout 10m -test.run TestWhatIsRestrictedLater
  ) >"$tmp/$p.log" 2>&1; then
    echo "ok $p"
  else
    touch "$tmp/$p.failed"
    echo "FAILED $p"
    tail -40 "$tmp/$p.log"
  fi
  echo "$(((${EPOCHREALTIME/./} - ${from/./}) / 1000000)) $p" >"$tmp/$p.secs"
}
export -f check
printf '%s\n' "$@" | xargs -P "${JOBS:-4}" -I{} bash -c 'check {}'

[ $# -lt 10 ] || echo "Slowest, in seconds: $(cat "$tmp"/*.secs | sort -rn | head -5 | paste -sd, | sed 's/,/, /g')"
skipped=$(find "$tmp" -name '*.skipped' | wc -l) failed=$(find "$tmp" -name '*.failed' | wc -l) done=$(find "$tmp" -name '*.secs' | wc -l)
[ "$skipped" = 0 ] || echo "SKIPPED for $skipped: that what is restricted later leaves the catalog. The check needs MARMOT_TEST_POSTGRES_DSN; see AGENTS.md"
echo "verify-plugins: $failed of $# failed"
[ "$failed" = 0 ] && [ "$done" = $# ]
