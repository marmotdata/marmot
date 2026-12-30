#!/usr/bin/env bash
# Asks a model the questions of the links suite once through Ask Marmot and once as an outside agent over MCP, and marks the answers by the truth. See README.md.
#
#   ask.sh <out>   out is what LINKS_OUT was when the suite ran with LINKS_KEEP=1
#
# The model and its key, prices and limit come from the environment, as for make evals: MARMOT_EVAL_MODEL, MARMOT_EVAL_API_KEY, MARMOT_EVAL_PRICE_*. MARMOT_EVAL_MAX_USD is for both routes together: the second gets what the first left.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../../.." && pwd)"
out="$(cd "${1:?name the folder that LINKS_OUT was}" && pwd)"
target="${MARMOT_E2E_TARGET:-$repo/test/e2e/stack/.stack${E2E_STACK_NAME:+-$E2E_STACK_NAME}/env}"
port="${LINKS_ASK_PORT:-18481}"
: "${MARMOT_EVAL_MODEL:?name the model}" "${MARMOT_EVAL_MAX_USD:?set the most that both routes may cost}" "${MARMOT_TEST_POSTGRES_DSN:?name a Postgres for the conversations, never one with data}"
# A command that every build and test goes through, such as one that waits for its turn
LINKS_HEAVY="${LINKS_HEAVY:-}"
export GOWORK=off MARMOT_EVAL_RUNS=1 MARMOT_EVAL_CASES_FILE="$out/cases.yaml"
# Only the two tests that ask are handed the key
key="${MARMOT_EVAL_API_KEY:-}"
unset MARMOT_EVAL_API_KEY
[ ! -e "$out/assistant" ] && [ ! -e "$out/outside" ] || { echo "ask.sh: $out already holds answers" >&2; exit 1; }

set -a
# shellcheck source=/dev/null
. "$target"
set +a
export MARMOT_EVAL_USERNAME="$MARMOT_ADMIN_USER" MARMOT_EVAL_PASSWORD="$MARMOT_ADMIN_PASSWORD"
scratch="$(mktemp -d "$out/server.XXXXXX")"
server=""
cleanup() {
  [ -z "$server" ] || { kill "$server" 2>/dev/null; wait "$server" 2>/dev/null; } || true
  rm -rf "$scratch"
}
trap cleanup EXIT

# Only a Marmot with the tag evalstack answers a caller as its own assistant, so Ask Marmot is asked of a second one on a copy of the database. The copy has no signing key, since the stack keeps the key that one is encrypted with to itself
container="marmot-e2e-db${E2E_STACK_NAME:+-$E2E_STACK_NAME}"
docker exec "$container" bash -ec 'dropdb -U marmot --if-exists links_ask; createdb -U marmot links_ask; pg_dump -U marmot marmot | psql -q -v ON_ERROR_STOP=1 -U marmot -d links_ask > /dev/null; psql -q -U marmot -d links_ask -c "DELETE FROM system_secrets"'
cd "$repo"
$LINKS_HEAVY go build -tags evalstack -o "$scratch/marmot" ./cmd/main.go
db="${MARMOT_E2E_DB_DSN#*@}"
db="${db%%/*}"
(
  unset "${!MARMOT_EVAL_@}" "${!MARMOT_E2E_@}"
  export HOME="$scratch" XDG_CONFIG_HOME="$scratch" KUBECONFIG=/dev/null
  export MARMOT_DATABASE_HOST="${db%:*}" MARMOT_DATABASE_PORT="${db##*:}" MARMOT_DATABASE_USER=marmot MARMOT_DATABASE_PASSWORD=marmot MARMOT_DATABASE_NAME=links_ask
  export MARMOT_SERVER_PORT="$port" MARMOT_SERVER_ROOT_URL="http://127.0.0.1:$port" MARMOT_SERVER_ALLOW_UNENCRYPTED=true MARMOT_TELEMETRY_ENABLED=false MARMOT_METRICS_ENABLED=false
  MARMOT_SERVER_ENCRYPTION_KEY="$(head -c 32 /dev/urandom | base64)"
  export MARMOT_SERVER_ENCRYPTION_KEY MARMOT_PLUGINS_DIR="$scratch/plugins" MARMOT_PLUGINS_AUTOINSTALL=false MARMOT_PLUGINS_UPDATES_ENABLED=false
  exec "$scratch/marmot" run
) > "$out/server.log" 2>&1 &
server=$!
for _ in $(seq 60); do
  curl -sf -o /dev/null "http://127.0.0.1:$port/readyz" && break
  kill -0 "$server" 2>/dev/null || { tail -5 "$out/server.log" >&2; exit 1; }
  sleep 1
done

spent() { grep -o '"usd": *[0-9.e-]*' "$1/meta.json" | tail -1 | grep -o '[0-9.e-]*$'; }
MARMOT_EVAL_API_KEY="$key" MARMOT_EVAL_URL="http://127.0.0.1:$port" MARMOT_EVAL_OUT="$out/assistant" $LINKS_HEAVY go test -tags eval -run '^TestAssistantEval$' -count=1 -timeout 1h -v ./internal/core/assistant/evals/ || echo "ask.sh: the route of Ask Marmot ended with a failure" >&2
[ -s "$out/assistant/meta.json" ] || { echo "ask.sh: what the first route cost isn't known, so the second isn't asked" >&2; exit 1; }
MARMOT_EVAL_MAX_USD="$(awk -v all="$MARMOT_EVAL_MAX_USD" -v first="$(spent "$out/assistant")" 'BEGIN { printf "%.4f", all - first }')"
export MARMOT_EVAL_MAX_USD
MARMOT_EVAL_API_KEY="$key" MARMOT_EVAL_URL="$MARMOT_URL" MARMOT_EVAL_OUT="$out/outside" $LINKS_HEAVY go test -tags eval -run '^TestOutsideAgentEval$' -count=1 -timeout 1h -v ./internal/core/assistant/evals/ || echo "ask.sh: the route over MCP ended with a failure" >&2

cd "$repo/test/e2e"
go run ./suites/links/cmd/mark -truth "$out/truth.json" "Ask Marmot=$out/assistant/results.json" "An outside agent over MCP=$out/outside/results.json" | tee "$out/marks.txt"
