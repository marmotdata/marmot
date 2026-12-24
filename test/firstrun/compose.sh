#!/usr/bin/env bash
# Checks with real Docker Compose that what reads Docker's socket is there after a yes and at no other time: before the question, after a no, once the yes is taken back and once its line is gone. The tests in deploy/quickstart play Docker themselves, so they cannot tell how a version of Compose reads the file.
#
#   compose.sh IMAGE [VERSION...]
#
# IMAGE is a Marmot built from this tree. Each VERSION is a release of Compose, which is downloaded, or "installed". Left out, they are the oldest one up.sh accepts and the installed one. It starts Marmot on the Docker it finds, refuses when there is one already, and removes it at the end. It needs curl, script and sha256sum.
set -euo pipefail

image="${1:?usage: $0 IMAGE [VERSION...]}"
shift
quickstart="$(cd "$(dirname "$0")/../../deploy/quickstart" && pwd)"
[[ $# -gt 0 ]] || set -- "$(sed -nE 's/.*needs Docker Compose ([0-9]+\.[0-9]+) or later.*/\1/p' "$quickstart/up.sh" | head -n 1).0" installed
project=(--filter label=com.docker.compose.project=marmot-up)
[[ -z "$(docker ps -aq "${project[@]}")$(docker volume ls -q "${project[@]}")" ]] || { echo 'this Docker has a Marmot already' >&2; exit 2; }
installed="$(docker info --format '{{range .ClientInfo.Plugins}}{{if eq .Name "compose"}}{{.Path}}{{end}}{{end}}')"
DOCKER_HOST="${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}"

work="$(mktemp -d)"
export DOCKER_HOST DOCKER_CONFIG="$work/config" HOME="$work/home"
unset DISPLAY WAYLAND_DISPLAY MARMOT_DIR MARMOT_PORT
mkdir -p "$DOCKER_CONFIG/cli-plugins" "$HOME"
folder="$HOME/marmot"
remove() { [[ ! -e "$folder/compose.yaml" ]] || (cd "$folder" && docker compose down -v --remove-orphans >/dev/null 2>&1) || true; rm -rf "$folder"; }
trap 'remove; rm -rf "$work"' EXIT

sed "s|ghcr.io/marmotdata/marmot:latest|$image|" "$quickstart/compose.yaml" >"$work/compose.yaml"
sed -e '/^@compose.yaml@$/{' -e "r $work/compose.yaml" -e 'd' -e '}' "$quickstart/up.sh" >"$work/up.sh"
take_back="$(sed -nE 's/^  # (printf .*MARMOT_SEES_DOCKER=.*)$/\1/p' "$quickstart/compose.yaml")"
[[ -n "$take_back" ]] || { echo 'compose.yaml no longer says how to take the yes back' >&2; exit 2; }

# get VERSION puts that Compose where docker looks for it.
get() {
  local plugin="$DOCKER_CONFIG/cli-plugins/docker-compose" name
  name="docker-compose-linux-$(uname -m)"
  rm -f "$plugin"
  if [[ "$1" == installed ]]; then
    cp "$installed" "$plugin"
  else
    curl -fsSL -o "$work/$name" "https://github.com/docker/compose/releases/download/v$1/$name"
    curl -fsSL "https://github.com/docker/compose/releases/download/v$1/$name.sha256" | (cd "$work" && sha256sum --quiet -c -)
    mv "$work/$name" "$plugin"
  fi
  chmod +x "$plugin"
}

fail() { echo "FAILED with Compose $version: $*" >&2; tail -n 5 "$work/said" | sed 's/setup#.*/setup#.../' >&2; exit 1; }

# expect COUNT WHEN: so many containers have Docker's socket, running or not, and Marmot is told of it only when there is one.
expect() {
  local id holders=0 told=no
  for id in $(docker ps -aq "${project[@]}"); do
    [[ "$(docker inspect -f '{{range .Mounts}}{{.Destination}} {{end}}' "$id")" != */var/run/docker.sock* ]] || holders=$((holders + 1))
  done
  [[ "$holders" == "$1" ]] || fail "$holders containers have Docker's socket $2, not $1"
  [[ -z "$(cd "$folder" && docker compose exec -T marmot printenv MARMOT_DOCKER_ENDPOINT || true)" ]] || told=yes
  [[ "$told" == "$([[ "$1" == 0 ]] && echo no || echo yes)" ]] || fail "Marmot is told where to find Docker: $told, $2"
  echo "ok  $version  $2: $holders"
}

without_terminal() { sh "$work/up.sh" </dev/null >"$work/said" 2>&1 || fail 'the line did not start Marmot'; }

# answer KEY gives it at a terminal once the question is there and what was typed before is thrown away.
answer() {
  : >"$work/said"
  rm -f "$work/keys"
  mkfifo "$work/keys"
  exec 3<>"$work/keys"
  (for _ in {1..600}; do
    if grep -q 'values of variables' "$work/said"; then sleep 2; printf '%s\r' "$1" >&3; break; fi
    sleep 0.2
  done) &
  script -qefc "sh '$work/up.sh'" "$work/said" <&3 >/dev/null || fail 'the line did not start Marmot'
  exec 3>&-
  wait
  grep -q 'values of variables' "$work/said" || fail 'nobody was asked'
}
unanswered() { sed -i /MARMOT_SEES_DOCKER/d "$folder/.env"; }

for asked in "$@"; do
  version="$asked"
  get "$asked"
  version="$(docker compose version --short)"
  without_terminal
  expect 0 'before anybody was asked'
  answer n
  expect 0 'after a no'
  unanswered
  answer y
  expect 1 'after a yes'
  (cd "$folder" && sh -c "$take_back") >"$work/said" 2>&1 || fail 'the yes could not be taken back'
  expect 0 'once the yes is taken back'
  without_terminal
  expect 0 'at the next start'
  unanswered
  answer y
  expect 1 'after another yes'
  unanswered
  without_terminal
  expect 0 'once the answer is gone'
  remove
done
