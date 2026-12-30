#!/usr/bin/env bash
# Brings up the Marmot the end-to-end suite runs against: a Postgres for Marmot (with pg_stat_statements) and Marmot itself built from this checkout, with Prometheus metrics on and the plugins the run needs. Everything is local and throwaway.
#
#   stack.sh up      build, start and write .stack/env
#   stack.sh down    stop Marmot and remove the database container
#   stack.sh status  print the env file if the stack answers
#
# Env (optional):
#   E2E_PLUGINS        comma-separated plugin ids to build into the plugins dir (default: none); faketools is the test plugin in internal/plugin/testdata
#   E2E_PORT           Marmot HTTP port (18080)
#   E2E_METRICS_PORT   Prometheus metrics port (19090)
#   E2E_DB_PORT        Marmot database port (28080), below 32768 so that no outgoing connection holds it
#   E2E_DB_IMAGE       Postgres image for the Marmot database (postgres:19), such as postgres:15 to run on the oldest supported version
#   E2E_STACK_NAME     a name for a second stack (its dir is .stack-<name>, its env file .stack-<name>/env)
#   E2E_DB_ARGS        extra Postgres server flags for the Marmot database, such as "-c log_lock_waits=on"
#   E2E_BUILD_TAGS     Go build tags for Marmot (production, which serves the UI and builds it first); empty for one that serves the API alone
#   E2E_EXTRA_ENV      colon-separated files of KEY=VALUE lines exported into Marmot's environment, such as the proxy's proxy.env or a plugin's stack.env
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"
# E2E_STACK_NAME runs a second stack beside the default one, with its own directory and database container; give it its own ports too.
name="${E2E_STACK_NAME:-}"
stack="$here/.stack${name:+-$name}"
port="${E2E_PORT:-18080}"
metrics_port="${E2E_METRICS_PORT:-19090}"
db_port="${E2E_DB_PORT:-28080}"
db_container="marmot-e2e-db${name:+-$name}"
db_image="${E2E_DB_IMAGE:-postgres:19}"

log() { printf '[stack] %s\n' "$*" >&2; }

wait_for_pg() {
  for _ in $(seq 1 60); do
    if docker exec "$1" pg_isready -q -U "$2" -h 127.0.0.1 2>/dev/null; then return 0; fi
    sleep 1
  done
  log "$1 did not become ready"
  return 1
}

stop_marmot() {
  if [[ -f "$stack/marmot.pid" ]]; then
    local pid
    pid="$(cat "$stack/marmot.pid")"
    kill "$pid" 2>/dev/null || true
    for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
    kill -9 "$pid" 2>/dev/null || true
    rm -f "$stack/marmot.pid" "$stack/marmot.https_proxy"
  fi
}

down() {
  stop_marmot
  docker rm -fv "$db_container" >/dev/null 2>&1 || true
  rm -f "$stack/env"
}

build_plugins() {
  mkdir -p "$stack/plugins"
  rm -f "$stack/plugins"/marmot-plugin-*
  local ids="${E2E_PLUGINS:-}"
  [[ -z "$ids" ]] && return 0
  IFS=',' read -r -a list <<< "$ids"
  for id in "${list[@]}"; do
    if [[ "$id" == faketools ]]; then
      (cd "$repo" && GOWORK=off go build -o "$stack/plugins/marmot-plugin-$id" "./internal/plugin/testdata/$id") || { log "building plugin $id failed"; return 1; }
      continue
    fi
    [[ -d "$repo/plugins/$id" ]] || { log "no plugin directory plugins/$id"; return 1; }
    # Each plugin pins its own plugin SDK, so it builds outside any workspace.
    (cd "$repo/plugins/$id" && GOWORK=off go build -o "$stack/plugins/marmot-plugin-$id" .) || { log "building plugin $id failed"; return 1; }
  done
  log "built ${#list[@]} plugin(s)"
}

# build_ui rebuilds the frontend into internal/staticfiles/build when its sources changed since the last build, or always with E2E_BUILD_UI=1.
build_ui() {
  local stamp="$repo/internal/staticfiles/build/.e2e-stamp"
  if [[ "${E2E_BUILD_UI:-}" != "1" && -f "$stamp" ]] && [[ -z "$(find "$repo/web/marmot/src" "$repo/web/marmot/messages" "$repo/web/marmot/static" "$repo/web/marmot/package.json" -newer "$stamp" -print -quit 2>/dev/null)" ]]; then
    return 0
  fi
  log "building the UI"
  (cd "$repo" && make frontend-build > "$here/.ui-build.log" 2>&1) || { log "UI build failed; see $here/.ui-build.log"; return 1; }
  touch "$stamp"
}

start_db() {
  docker run -d --name "$db_container" --memory 1g \
    -e POSTGRES_USER=marmot -e POSTGRES_PASSWORD=marmot -e POSTGRES_DB=marmot \
    -p "127.0.0.1:$db_port:5432" "$db_image" \
    -c shared_preload_libraries=pg_stat_statements -c compute_query_id=on -c pg_stat_statements.track=all ${E2E_DB_ARGS:-}
}

# require_free_ports stops the stack when something already listens where Marmot is to. Marmot would fail to start there, and the tests would sign in to the other one and change it.
require_free_ports() {
  local p
  for p in "$port" "$metrics_port"; do
    if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
      log "port $p: address already in use; set E2E_PORT and E2E_METRICS_PORT to free ones"
      return 1
    fi
  done
}

marmot_runs() { kill -0 "$(cat "$stack/marmot.pid")" 2>/dev/null; }

up() {
  down
  require_free_ports
  mkdir -p "$stack/files"
  umask 077

  log "starting $db_container on 127.0.0.1:$db_port"
  local said tries=1
  until said="$(start_db 2>&1)"; do
    printf '%s\n' "$said" >&2
    # Something else may hold the port for a moment, as an outgoing connection does. That is no fault of the stack's, so it gets one retry.
    if [ "$tries" -gt 1 ] || ! printf '%s' "$said" | grep -qiE 'port is already allocated|address already in use'; then return 1; fi
    tries=2
    log "port $db_port was taken, trying once more"
    docker rm -fv "$db_container" >/dev/null 2>&1 || true
    sleep 3
  done
  wait_for_pg "$db_container" marmot
  docker exec "$db_container" psql -q -U marmot -d marmot -c 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements' >/dev/null

  # The production tag embeds the built UI; without it Marmot serves no pages and the browser journeys cannot run.
  local tags="${E2E_BUILD_TAGS-production}"
  [[ "$tags" != *production* ]] || build_ui
  log "building marmot"
  (cd "$repo" && GOWORK=off go build -tags "$tags" -o "$stack/marmot" ./cmd/main.go)
  build_plugins

  local key password token apikey
  key="$(head -c 32 /dev/urandom | base64)"
  password="$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 20)"
  printf '%s' "$password" > "$stack/admin-password"
  # The builds take a while, so the ports may have been taken since.
  require_free_ports
  (
    if [[ -n "${E2E_EXTRA_ENV:-}" ]]; then
      IFS=':' read -r -a extra <<< "$E2E_EXTRA_ENV"
      set -a
      for f in "${extra[@]}"; do [[ -n "$f" ]] && . "$f"; done
      set +a
    fi
    export MARMOT_DATABASE_HOST=127.0.0.1 MARMOT_DATABASE_PORT="$db_port" MARMOT_DATABASE_USER=marmot MARMOT_DATABASE_PASSWORD=marmot MARMOT_DATABASE_NAME=marmot
    export MARMOT_SERVER_PORT="$port" MARMOT_SERVER_ROOT_URL="http://127.0.0.1:$port" MARMOT_SERVER_ALLOW_UNENCRYPTED=true MARMOT_SERVER_ENCRYPTION_KEY="$key"
    export MARMOT_AUTH_ADMIN_PASSWORD_FILE="$stack/admin-password"
    export MARMOT_METRICS_ENABLED=true MARMOT_METRICS_PORT="$metrics_port"
    export MARMOT_TELEMETRY_ENABLED=false MARMOT_LOGGING_FORMAT=json MARMOT_LOGGING_LEVEL="${E2E_LOG_LEVEL:-info}"
    # File-based plugins (sqlite, duckdb, markdown, openapi, asyncapi) may only read paths Marmot allows; tests put their fixtures under this one.
    export MARMOT_PLUGINS_ALLOWED_FILE_PATHS="$stack/files"
    export MARMOT_PLUGINS_DIR="$stack/plugins" MARMOT_PLUGINS_AUTOINSTALL=false MARMOT_PLUGINS_UPDATES_ENABLED=false MARMOT_PLUGIN_CACHE_DIR="$stack/plugin-cache"
    nohup "$stack/marmot" run > "$stack/marmot.log" 2>&1 &
    echo $! > "$stack/marmot.pid"
    # Marmot hides its environment from other processes, so a test that must know its proxy reads it here.
    echo "${HTTPS_PROXY:-}" > "$stack/marmot.https_proxy"
  )
  local url="http://127.0.0.1:$port"
  local ready=""
  for _ in $(seq 1 90); do
    if curl -sf -o /dev/null "$url/readyz"; then ready=1; break; fi
    marmot_runs || { log "marmot exited; see $stack/marmot.log"; tail -20 "$stack/marmot.log" >&2; return 1; }
    sleep 1
  done
  [[ -n "$ready" ]] || { log "marmot did not answer on $url"; return 1; }
  # An answer may come from another Marmot that took the port meanwhile, in which case this one stops as soon as it tries to listen.
  sleep 1
  marmot_runs || { log "marmot exited, and what answers on $url is not this stack's; see $stack/marmot.log"; tail -20 "$stack/marmot.log" >&2; return 1; }

  token="$(curl -sf -X POST "$url/api/v1/users/login" -H 'Content-Type: application/json' -d "{\"username\":\"admin\",\"password\":\"$password\"}" | jq -r .access_token)"
  apikey="$(curl -sf -X POST "$url/api/v1/users/apikeys" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' -d '{"name":"e2e","expires_in_days":1}' | jq -r .key)"
  [[ -n "$apikey" && "$apikey" != null ]] || { log "could not mint an API key"; return 1; }

  cat > "$stack/env" <<ENV
MARMOT_URL=$url
MARMOT_AUTH=apikey
MARMOT_API_KEY=$apikey
MARMOT_ADMIN_USER=admin
MARMOT_ADMIN_PASSWORD=$password
MARMOT_METRICS_URL=http://127.0.0.1:$metrics_port/metrics
MARMOT_BIN=$stack/marmot
MARMOT_LOG=$stack/marmot.log
MARMOT_E2E_LOCAL=1
MARMOT_E2E_FILES_DIR=$stack/files
MARMOT_E2E_DB_DSN=postgres://marmot:marmot@127.0.0.1:$db_port/marmot?sslmode=disable
ENV
  log "Marmot is at $url; env in $stack/env"
}

status() {
  [[ -f "$stack/env" ]] || { log "no stack"; return 1; }
  # shellcheck disable=SC1091
  . "$stack/env"
  curl -sf -o /dev/null "$MARMOT_URL/api/v1/mrn/resolve?mrn=x" -H "X-API-Key: $MARMOT_API_KEY" || curl -s -o /dev/null -w '%{http_code}\n' "$MARMOT_URL/"
  cat "$stack/env"
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  status) status ;;
  *) echo "usage: $0 up|down|status" >&2; exit 2 ;;
esac
