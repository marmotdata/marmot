#!/usr/bin/env bash
# Load and profiling runs against a throwaway Marmot from this checkout (the e2e stack). Artefacts go to test/load/.results/<time>/.
#
#   run.sh smoke     fresh stack, seed scale S, k6 smoke profile (about two minutes, error-rate ceiling); exits non-zero when the ceiling is crossed
#   run.sh profile   fresh stack, seed scale M, an A/A pair, then each full-profile scenario with pprof captures and Postgres statistics per phase
#
# Env (optional):
#   E2E_STACK_NAME, E2E_PORT, E2E_METRICS_PORT, E2E_DB_PORT   the stack to use (default name "load" on 18280/19280/55680)
#   SCALE (S for smoke, M for profile), SEED (1)
#   REUSE=1          use the running stack and the catalog in CATALOG instead of a fresh stack and seed
#   KEEP_STACK=1     leave the stack, fixture and observability up afterwards
#   SCENARIOS        profile phases in order (search,lineage,glossary,mcp,ui,ingest_100,ingest_1000,plugin_runs)
#   AA_SCENARIO      scenario run twice first for the noise floor (search); empty skips the A/A pair
#   WARMUP (15), CAPTURE (60)   seconds before and length of each phase's pprof capture window
#   DURATION, ITERATIONS        shorten every rate scenario or fixed-iteration scenario (tooling checks)
#   SEED_JOB_RUNS    1 to seed the scale's pipelines and job runs (default 1 for profile, 0 for smoke)
#   OBSERVABILITY=1  start local Pyroscope and Grafana and push each phase's profiles there (default 1 for profile)
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
mode="${1:-}"
[[ "$mode" == smoke || "$mode" == profile ]] || { echo "usage: $0 smoke|profile" >&2; exit 2; }

export E2E_STACK_NAME="${E2E_STACK_NAME:-load}"
export E2E_PORT="${E2E_PORT:-18280}" E2E_METRICS_PORT="${E2E_METRICS_PORT:-19280}" E2E_DB_PORT="${E2E_DB_PORT:-55680}"
export LOAD_FIXTURE_PORT="${LOAD_FIXTURE_PORT:-$((E2E_DB_PORT + 1))}" LOAD_TINY_PORT="${LOAD_TINY_PORT:-$((E2E_DB_PORT + 2))}"
export E2E_PLUGINS="${E2E_PLUGINS:-postgresql}" E2E_EXTRA_ENV="${E2E_EXTRA_ENV:-$here/stack.env}"
stack_env="$repo/test/e2e/stack/.stack-$E2E_STACK_NAME/env"
export MARMOT_E2E_TARGET="${MARMOT_E2E_TARGET:-$stack_env}"

if [[ "$mode" == smoke ]]; then scale="${SCALE:-S}"; jobruns="${SEED_JOB_RUNS:-0}"; obs="${OBSERVABILITY:-0}"; else scale="${SCALE:-M}"; jobruns="${SEED_JOB_RUNS:-1}"; obs="${OBSERVABILITY:-1}"; fi
seed="${SEED:-1}"
run_id="$(date -u +%Y%m%dT%H%M%SZ)"
res="$here/.results/$run_id"
mkdir -p "$res"
pprof_url="http://127.0.0.1:$E2E_METRICS_PORT/debug/pprof"
pyroscope="http://127.0.0.1:${PYROSCOPE_PORT:-4240}"

log() { printf '[load %s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }

cleanup() {
  [[ "${KEEP_STACK:-}" == 1 || "${REUSE:-}" == 1 ]] && return 0
  log "bringing the stack and fixture down"
  (cd "$repo/test/e2e" && ./stack/stack.sh down) || true
  docker compose -f "$here/fixture/compose.yml" down -v >/dev/null 2>&1 || true
  [[ "$obs" == 1 ]] && docker compose -f "$here/observability/compose.yml" down >/dev/null 2>&1 || true
}

up() {
  if [[ "${REUSE:-}" == 1 ]]; then
    [[ -f "$MARMOT_E2E_TARGET" ]] || { log "REUSE=1 but no env file at $MARMOT_E2E_TARGET"; exit 1; }
    return 0
  fi
  trap cleanup EXIT
  log "starting the fixture and a fresh stack ($E2E_STACK_NAME on :$E2E_PORT)"
  # Rootless Docker's port forwarder sometimes refuses a port while many containers start at once; container start-up gets one retry.
  if ! docker compose -f "$here/fixture/compose.yml" up -d --wait > "$res/fixture.log" 2>&1; then
    if grep -q "failed to set up container networking" "$res/fixture.log"; then
      log "fixture start hit a Docker networking error; retrying once"
      docker compose -f "$here/fixture/compose.yml" down -v >/dev/null 2>&1 || true
      sleep 3
      docker compose -f "$here/fixture/compose.yml" up -d --wait >> "$res/fixture.log" 2>&1 || { log "fixture failed; see $res/fixture.log"; exit 3; }
    else
      log "fixture failed; see $res/fixture.log"; exit 3
    fi
  fi
  (cd "$repo/test/e2e" && ./stack/stack.sh up) > "$res/stack.log" 2>&1 || { log "stack failed; see $res/stack.log"; exit 3; }
}

seed_catalog() {
  if [[ "${REUSE:-}" == 1 ]]; then
    cp "${CATALOG:?REUSE=1 needs CATALOG, the catalog JSON from the seeder}" "$res/catalog.json"
    return 0
  fi
  local extra=()
  [[ "$jobruns" == 1 ]] && extra=(-job-runs -fixture "127.0.0.1:$LOAD_TINY_PORT:load:load")
  log "seeding scale $scale (seed $seed)"
  (cd "$here/seed" && GOWORK=off go run . -scale "$scale" -seed "$seed" -concurrency "${SEED_CONCURRENCY:-4}" -out "$res/catalog.json" "${extra[@]}") 2> "$res/seed.log" | tee "$res/seed.txt"
  "$here/scripts/pg.sh" analyze > /dev/null
}

k6run() { # k6run <results dir> <profile> [scenarios]
  local dir="$1" profile="$2" scenarios="${3:-}"
  mkdir -p "$dir"
  (cd "$here/k6" && k6 run -q --no-color -e PROFILE="$profile" ${scenarios:+-e SCENARIOS="$scenarios"} -e CATALOG="$res/catalog.json" -e RESULTS_DIR="$dir" \
    -e RUN_ID="$run_id" -e LOAD_FIXTURE_PORT="$LOAD_FIXTURE_PORT" -e LOAD_TINY_PORT="$LOAD_TINY_PORT" ${DURATION:+-e DURATION="$DURATION"} ${ITERATIONS:+-e ITERATIONS="$ITERATIONS"} main.js) \
    > "$dir/k6.txt" 2> "$dir/k6.log"
}

# capture takes one window of CPU, mutex, block and allocation profiles plus heap and goroutine snapshots, named <run>-<phase>-<kind>.pprof.
capture() { # capture <dir> <phase>
  local dir="$1" phase="$2" secs="${CAPTURE:-60}" p="$1/$run_id-$2" pids=() kind
  for kind in cpu mutex block allocs; do
    local path="$kind"; [[ "$kind" == cpu ]] && path=profile
    curl -sf -o "$p-$kind.pprof" "$pprof_url/$path?seconds=$secs" &
    pids+=($!)
  done
  # Wait for the captures only; a bare wait would also reap the k6 run started beside them.
  wait "${pids[@]}" || log "a $phase profile capture failed"
  curl -sf -o "$p-heap.pprof" "$pprof_url/heap"
  curl -sf -o "$p-goroutine.pprof" "$pprof_url/goroutine"
  date -u +%s > "$dir/capture-until"
}

# push sends a phase's profiles to the local Pyroscope labelled with the run, phase and scale; the Go side cannot read k6 baggage without a new dependency, so each capture window stands for one scenario.
push() { # push <dir> <phase> <from> <until>
  [[ "$obs" == 1 ]] || return 0
  local f kind name
  for f in "$1"/*.pprof; do
    kind="$(basename "$f" .pprof)"; kind="${kind##*-}"
    name="marmot.$kind%7Bscenario%3D$2%2Crun%3D$run_id%2Cscale%3D$scale%7D"
    curl -sf -o /dev/null -X POST "$pyroscope/ingest?name=$name&format=pprof&from=$3&until=$4" --data-binary "@$f" || log "pushing $f to Pyroscope failed"
  done
}

phase() { # phase <name> <scenario>
  local name="$1" scenario="$2" dir="$res/$1" since from k6pid rc=0
  mkdir -p "$dir"
  "$here/scripts/pg.sh" reset
  since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; from="$(date -u +%s)"
  log "phase $name: scenario $scenario"
  k6run "$dir" full "$scenario" &
  k6pid=$!
  sleep "${WARMUP:-15}"
  capture "$dir" "$name"
  wait "$k6pid" || rc=$?
  echo "$rc" > "$dir/k6.exit"
  "$here/scripts/pg.sh" snapshot "$dir"
  "$here/scripts/pg.sh" logs "$dir" "$since" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  push "$dir" "$name" "$((from + ${WARMUP:-15}))" "$(cat "$dir/capture-until")"
  grep -E "^profile" "$dir/k6.txt" | sed "s/^/[load] $name: /" >&2 || true
}

git -C "$repo" rev-parse HEAD > "$res/git-sha" 2>/dev/null || true
up
seed_catalog

if [[ "$mode" == smoke ]]; then
  log "running the smoke profile"
  rc=0
  k6run "$res" smoke || rc=$?
  cat "$res/k6.txt"
  log "results in $res (k6 exit $rc)"
  exit "$rc"
fi

if [[ "$obs" == 1 ]]; then
  log "starting Pyroscope and Grafana (Grafana on http://127.0.0.1:${GRAFANA_PORT:-3240})"
  docker compose -f "$here/observability/compose.yml" up -d > "$res/observability.log" 2>&1
  for _ in $(seq 1 90); do curl -sf -o /dev/null "$pyroscope/ready" && break; sleep 1; done
fi
curl -sf -o /dev/null "$pprof_url/" || { log "no pprof on $pprof_url; the stack needs MARMOT_METRICS_PPROF_ENABLED=true (stack.env)"; exit 1; }
"$here/scripts/pg.sh" explain-on > /dev/null
# explain-on closes Marmot's idle database connections; a few throwaway requests let the pool replace them before any phase measures errors.
. "$MARMOT_E2E_TARGET"
for _ in $(seq 1 30); do curl -s -o /dev/null -H "X-API-Key: $MARMOT_API_KEY" "$MARMOT_URL/api/v1/search?q=warmup&limit=1" || true; done
sleep 2

if [[ -n "${AA_SCENARIO-search}" ]]; then
  phase aa1 "${AA_SCENARIO:-search}"
  phase aa2 "${AA_SCENARIO:-search}"
fi
IFS=',' read -r -a list <<< "${SCENARIOS:-search,lineage,glossary,mcp,ui,ingest_100,ingest_1000,plugin_runs}"
for s in "${list[@]}"; do phase "$s" "$s"; done
"$here/scripts/pg.sh" explain-off > /dev/null
log "results in $res"
