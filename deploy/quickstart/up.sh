#!/bin/sh
# Starts Marmot on this machine and opens it. Run it again at any time: it starts what is not running and changes nothing else.
#
# It needs Docker, never asks for root and writes only into its own folder, ~/marmot or the one MARMOT_DIR names.
# make quickstart-file puts compose.yaml into it, so there is nothing more to fetch than the images.
set -eu

say() { printf '%s\n' "$*"; }
stop() {
    say "$*" >&2
    exit 1
}

# Standard input is this script when it is piped into sh, so nothing may read it.
compose() { docker compose --project-directory "$dir" -f "$dir/compose.yaml" "$@" </dev/null; }

check_docker() {
    command -v docker >/dev/null 2>&1 || stop "Marmot needs Docker, which is not on this machine. Install it from https://docs.docker.com/get-started/get-docker/ and run the same line again."
    if ! said=$(docker version --format '{{.Server.Version}}' 2>&1 </dev/null); then
        case "$said" in
            *"permission denied while trying to connect"*) stop "Your user may not use Docker on this machine. https://docs.docker.com/engine/install/linux-postinstall/ says how to allow it. Then run the same line again." ;;
            *) stop "Docker is not running. Open Docker Desktop, or start the docker service if this is a server, and run the same line again." ;;
        esac
    fi
    version=$(docker compose version --short 2>/dev/null </dev/null || true)
    version=${version#v}
    major=${version%%.*}
    minor=${version#*.}
    minor=${minor%%.*}
    case "$major$minor" in '' | *[!0-9]*) major=0 minor=0 ;; esac
    if [ "$major" -lt 2 ] || { [ "$major" -eq 2 ] && [ "$minor" -lt 20 ]; }; then
        stop "Marmot needs Docker Compose 2.20 or later, and this machine has ${version:-none}. https://docs.docker.com/compose/install/ says how to get it. Then run the same line again."
    fi
}

make_folder() {
    dir=${MARMOT_DIR:-${HOME:?}/marmot}
    cannot_write="Nothing could be written into $dir. Either the disk is full or your user may not write there. Put that right and run the same line again."
    if [ ! -e "$dir/compose.yaml" ]; then
        # What an earlier run may have left before it was stopped is fine, anything else is somebody's.
        others=$(find "$dir/" -mindepth 1 -maxdepth 1 ! -name .env ! -name 'compose.yaml.new*' 2>/dev/null || true)
        [ -z "$others" ] || stop "$dir is already used for something else. Put MARMOT_DIR=another-folder before sh in the line and run it again."
        mkdir -p "$dir" 2>/dev/null || stop "$dir could not be made. Put MARMOT_DIR=another-folder before sh in the line and run it again."
        # Under a name of its own, as somebody may paste the line twice.
        { compose_file >"$dir/compose.yaml.new.$$" && mv "$dir/compose.yaml.new.$$" "$dir/compose.yaml"; } 2>/dev/null || stop "$cannot_write"
    fi
    dir=$(cd "$dir" 2>/dev/null && pwd) || stop "$dir cannot be opened. Put MARMOT_DIR=another-folder before sh in the line and run it again."
    grep -q '^# Marmot on your own machine' "$dir/compose.yaml" || stop "$dir has a compose.yaml that is not Marmot's. Put MARMOT_DIR=another-folder before sh in the line and run it again."
}

# taken PORT: something on this machine answers there. Without curl nobody can tell, and Docker says so later.
taken() {
    command -v curl >/dev/null 2>&1 || return 1
    code=0
    curl -s --noproxy "*" -m 2 -o /dev/null "http://127.0.0.1:$1/" </dev/null || code=$?
    [ "$code" -ne 7 ]
}

valid_port() {
    case "$1" in '' | 0* | *[!0-9]* | ??????*) return 1 ;; esac
    [ "$1" -le 65535 ]
}

choose_port() {
    if [ -n "${MARMOT_PORT:-}" ] && ! valid_port "$MARMOT_PORT"; then
        stop "MARMOT_PORT is $MARMOT_PORT, and a port is a number from 1 to 65535. Change it in the line and run it again."
    fi
    # Compose says which port it takes from .env, as it alone knows how it reads that file.
    settings=$(unset MARMOT_PORT && compose config) || stop "Docker cannot use $dir/compose.yaml or $dir/.env, and says why above. Put that right and run the same line again."
    saved=$(say "$settings" | sed -nE 's/^ *MARMOT_SERVER_PORT: *"?([^"]*)"?$/\1/p')
    valid_port "$saved" || stop "MARMOT_PORT in $dir/.env has to be a number from 1 to 65535. Change it and run the same line again."
    port=${MARMOT_PORT:-$saved}
    if [ -z "$running" ] && taken "$port"; then
        if [ -n "${MARMOT_PORT:-}" ]; then stop "Port $port is taken by another program. Put another port in the line and run it again."; fi
        [ "$port" = 8080 ] || stop "Port $port is taken by another program. Stop that program, or change MARMOT_PORT in $dir/.env, and run the same line again."
        while taken "$port"; do
            port=$((port + 1))
            [ "$port" -lt 8100 ] || stop "Every port from 8080 to 8099 is taken. Write MARMOT_PORT= and a free port into $dir/.env and run the same line again."
        done
        say "Port 8080 is taken by another program, so Marmot uses $port."
    fi
    # Kept, so that the next start has the same address.
    if [ "$port" != "$saved" ]; then { printf '\nMARMOT_PORT=%s\n' "$port" >>"$dir/.env"; } 2>/dev/null || stop "$cannot_write"; fi
    MARMOT_PORT=$port
    export MARMOT_PORT
}

# look sets known when we have containers, running when one is up or trying to be, and failed when one has been failing.
look() {
    known='' running='' failed=''
    for id in $(compose ps -aq 2>/dev/null); do
        known=yes
        state=$(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}} {{.RestartCount}}' "$id" 2>/dev/null </dev/null || true)
        case "$state" in running* | restarting*) running=yes ;; esac
        case "$state" in
            *" healthy "* | *" 0") ;;
            *) failed=yes ;;
        esac
        case "$state" in restarting* | *unhealthy*) failed=yes ;; esac
    done
}

# healthy SERVICE
healthy() {
    id=$(compose ps -q "$1" 2>/dev/null) && [ -n "$id" ] &&
        [ "$(docker inspect -f '{{.State.Health.Status}}' "$id" 2>/dev/null </dev/null)" = healthy ]
}

# last SERVICE PATTERN: what follows the pattern in the newest line of the service's log that has it, since this run began.
last() { compose logs --no-color --no-log-prefix --tail 200 ${began:+--since "$began"} "$1" 2>/dev/null | sed -nE "s/^.*($2) *//p" | tail -n 1 | tr -d '\000-\037' | sed 's/\.$//'; }

# database_failed: Postgres itself failed in this run, and not init, Docker or a lost password.
database_failed() {
    [ -z "$(last init 'Error:')" ] || return 1
    case "$reason" in
        *'password authentication failed'*) return 1 ;;
        *'pinging database'*FATAL*) return 0 ;;
    esac
    [ -z "$database" ] || return 0
    id=$(compose ps -aq postgres 2>/dev/null)
    case "$(docker inspect -f '{{.State.Status}} {{.State.Health.Status}} {{.RestartCount}}' "$id" 2>/dev/null </dev/null)" in restarting* | exited* | *unhealthy* | *" starting "[1-9]*) return 0 ;; esac
    return 1
}

# never_used: Marmot makes its encryption key once the database has answered, so without one there is nothing to lose. When nobody can tell, it says no.
never_used() {
    [ "$(compose run --rm --no-deps -T --entrypoint sh marmot -c 'test -e /var/lib/marmot/encryption.key || echo none' 2>/dev/null)" = none ]
}

why() {
    if [ -z "$(compose ps -aq 2>/dev/null)" ]; then
        say "Docker could not get Marmot ready, and says why above. If it could not download, the internet connection may be the reason. Once that is put right, run the same line again."
        return
    fi
    database=''
    reason=$(last init 'Error:')
    [ -n "$reason" ] || reason=$(last marmot 'Error:')
    [ -n "$reason" ] || database=$(last postgres '(FATAL|PANIC):')
    reason=${reason:-$database}
    # Stopped while it was being made, a database never works.
    if database_failed && never_used; then
        say "The database was not made completely. If you have never used this Marmot, delete it with this and run the same line again: docker compose -f \"$dir/compose.yaml\" down -v"
        return
    fi
    say "Marmot did not start: ${reason:-Docker says why above}. Once that is put right, run the same line again."
}

open_browser() {
    [ -z "${SSH_CONNECTION:-}${SSH_TTY:-}" ] || return 0
    if [ "$(uname -s)" = Darwin ]; then
        open "$1" >/dev/null 2>&1 </dev/null || true
    elif [ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && command -v xdg-open >/dev/null 2>&1; then
        # Beside the script, as it may stay until the browser is closed.
        (xdg-open "$1" >/dev/null 2>&1 </dev/null &)
    fi
}

compose_file() {
    cat <<'COMPOSE'
@compose.yaml@
COMPOSE
}

main() {
    # Settings meant for another project would send Compose to the wrong place.
    unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES CDPATH
    trap 'say "Stopped. Marmot may still go on starting by itself. Run the same line again to open it." >&2; exit 130' INT TERM
    check_docker
    make_folder
    look
    choose_port
    if [ -n "$known" ]; then say "Starting Marmot."; else say "Starting Marmot. The first time takes a minute or two."; fi
    # By Docker's own clock, which may not be this machine's.
    began=$(docker info --format '{{.SystemTime}}' 2>/dev/null </dev/null || true)
    # Compose leaves a container that waits to be restarted as it is, so one that has been failing is made anew. The data is in volumes and stays.
    if ! compose up -d --wait ${failed:+--force-recreate} && ! healthy marmot; then
        stop "$(why)"
    fi
    said=$(compose exec -T marmot marmot setup-link) || stop "Marmot runs at http://127.0.0.1:$port, but gave no link to set it up. Run the same line again."
    say ''
    say "$said"
    if [ -n "${SSH_CONNECTION:-}" ]; then
        say "To open it on your own computer, log in from there once more with this added to your ssh command: -L $port:127.0.0.1:$port"
    fi
    open_browser "${said##* }"
}

# On the last line, so that half a download does nothing.
main
