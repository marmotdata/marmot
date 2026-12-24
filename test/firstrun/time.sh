#!/usr/bin/env bash
# Plays a person's first run of Marmot once and times it against bar.json: the documented line, the setup link it prints, the sample company, the first question and the sample's removal. It exits 1 when any step fails or misses the bar, and never tries a step again.
#
#   time.sh cold|warm [results.json]
#
# cold means no image is on the machine, warm that the images are and the volumes are not. The caller sees to both and to removing what the line started. The result also goes to standard output.
#
# Env (optional):
#   FIRSTRUN_LINE  the line a person pastes (curl -fsSL https://marmotdata.io/up | sh)
#   FIRSTRUN_URL   where Marmot answers (http://127.0.0.1:8080)
set -uo pipefail

cache="${1:-}"
[[ "$cache" == cold || "$cache" == warm ]] || { echo "usage: $0 cold|warm [results.json]" >&2; exit 2; }
for tool in curl jq; do command -v "$tool" >/dev/null || { echo "$tool is needed" >&2; exit 2; }; done
out="${2:-/dev/null}"
if [[ "$cache" == cold && -n "$(docker image ls -q ghcr.io/marmotdata/marmot 2>/dev/null)$(docker image ls -q postgres 2>/dev/null)" ]]; then echo 'not cold: an image of Marmot or Postgres is on this machine' >&2; exit 2; fi
line="${FIRSTRUN_LINE:-curl -fsSL https://marmotdata.io/up | sh}"
url="${FIRSTRUN_URL:-http://127.0.0.1:8080}"
bar="$(dirname "$0")/bar.json"
# Twice the bar, so a miss is measured and not only cut off.
give_up=$(($(jq ".${cache}_seconds_max" "$bar") * 2))

umask 077
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
steps='[]'
failed=0
token=''
began="$(date +%s.%N)"
# A server that already answers would be timed in place of the one the line starts.
curl -s -m 5 -o /dev/null "$url/readyz" && { echo "something already answers at $url" >&2; exit 2; }

elapsed() { jq -n --arg from "$1" --arg to "$(date +%s.%N)" '(($to | tonumber) - ($from | tonumber)) * 100 | round / 100'; }

# api METHOD PATH [BODY]: prints the answer, and fails unless the status is 2xx. Secrets go through files, never on the command line.
api() {
  printf '%s' "${3:-}" >"$work/body"
  printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
  curl -sf -m 30 -X "$1" "$url$2" -H "@$work/auth" -H 'Content-Type: application/json' --data-binary "@$work/body"
}

# step NAME FUNCTION: the function says why it failed on standard output.
step() {
  local from why ok=true
  from="$(date +%s.%N)"
  why="$("$2")" || { ok=false; failed=1; }
  steps="$(jq --arg name "$1" --argjson ok "$ok" --arg why "$why" --argjson seconds "$(elapsed "$from")" '. + [{name: $name, ok: $ok, seconds: $seconds} + (if $ok then {} else {why: $why} end)]' <<<"$steps")"
}

start() {
  timeout "$give_up" sh -c "$line" >"$work/said" 2>&1 </dev/null || { echo "the line failed: $(tail -n 1 "$work/said" | sed 's/#.*//')"; return 1; }
}

ready() {
  while ! curl -sf -m 5 -o /dev/null "$url/readyz"; do
    ((SECONDS < give_up)) || { echo "Marmot was not ready after ${give_up} s"; return 1; }
    sleep 0.2
  done
}

known_password() {
  local status
  status="$(curl -s -m 30 -o /dev/null -w '%{http_code}' "$url/api/v1/users/login" -H 'Content-Type: application/json' -d '{"username":"admin","password":"admin"}')"
  case "$status" in
    401) ;;
    200) echo 'admin still signs in with the password printed in the docs'; return 1 ;;
    *) echo "signing in as admin answered $status, not 401"; return 1 ;;
  esac
}

setup_link() {
  local code password
  code="$(grep -oE 'https?://[^ ]+/setup#[^ ]+' "$work/said" | head -n 1 | cut -d '#' -f 2-)"
  [[ -n "$code" ]] || { echo 'the line printed no setup link'; return 1; }
  password="$(head -c 18 /dev/urandom | base64)"
  api POST /api/v1/users/setup "$(printf '%s\n%s' "$code" "$password" | jq -Rn '{code: input, new_password: input}')" | jq -er .access_token >"$work/token" || { echo 'the setup link did not sign the person in'; return 1; }
}

sample() {
  [[ -n "$token" ]] || { echo 'not signed in'; return 1; }
  while [[ "$(api GET /api/v1/sample | jq -r .state)" != loaded ]]; do
    ((SECONDS < give_up)) || { echo 'the sample company was not loaded'; return 1; }
    sleep 0.2
  done
  local id
  id="$(api GET '/api/v1/search?q=bookings&types=asset&limit=20' | jq -er '[.results[] | select(.name | test("(^|[.])bookings$"))][0].id')" || { echo 'search did not find bookings'; return 1; }
  api GET "/api/v1/lineage/assets/$id?limit=1&direction=both" | jq -e '.edges | length > 0' >/dev/null || { echo 'bookings has no lineage'; return 1; }
}

first_question() {
  local ask
  ask="$(api GET /api/v1/sample | jq -e '{source: .source, statement: .questions[0].sql}')" || { echo 'the sample has no questions'; return 1; }
  api POST /api/v1/query/run "$ask" | jq -e '.rows | length > 0' >/dev/null || { echo 'the first question gave no rows'; return 1; }
}

removed() {
  [[ "$(api DELETE /api/v1/sample | jq -r .state)" == absent ]] || { echo 'the sample company was not removed'; return 1; }
  api GET '/api/v1/search?q=bookings&types=asset&limit=20' | jq -e '.results | length == 0' >/dev/null || { echo 'search still finds bookings'; return 1; }
}

not_yet() { echo 'not measured yet: nothing to measure exists'; return 1; }

step 'start' start
step 'ready' ready
step 'known password refused' known_password
step 'setup link' setup_link
token="$(cat "$work/token" 2>/dev/null)"
step 'sample ready' sample
total="$(elapsed "$began")"
step 'first question' first_question
step 'sample removed' removed
step 'actions, fields and words' not_yet
step 'download and memory' not_yet

result="$(jq -n --slurpfile bar "$bar" --arg cache "$cache" --arg arch "$(uname -m)" --argjson seconds "$total" --argjson steps "$steps" --argjson failed "$failed" \
  '($bar[0][$cache + "_seconds_max"]) as $max | {cache: $cache, arch: $arch, seconds_to_sample: $seconds, seconds_max: $max, passed: ($failed == 0 and $seconds <= $max), steps: $steps}')"
printf '%s\n' "$result" | tee "$out"
jq -e .passed <<<"$result" >/dev/null
