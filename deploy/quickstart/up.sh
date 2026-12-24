#!/bin/sh
# Starts Marmot on this machine and opens it. Run it again at any time: it starts what is not running and changes nothing else.
#
#   ... | sh -s upgrade   goes to the version this script carries, and saves the database first
#   ... | sh -s back      goes back to the version and the database from before the last upgrade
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
compose() { compose_reading "$@" </dev/null; }
compose_reading() { docker compose --project-directory "$dir" -f "$file" "$@"; }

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

# tag: the version in a line that names Marmot's image, and nothing when it is not a release.
tag() { sed -nE "s#^ *image: *[\"']?ghcr\.io/marmotdata/marmot:([0-9]+\.[0-9]+\.[0-9]+(-[-0-9A-Za-z.]+)?)[\"']?[[:space:]]*(\#.*)?\$#\1#p" | head -n 1; }

# version: the one the marmot service has in the Compose file on standard input.
version() { sed -n '/^  marmot:/,/^  [^ #]/p' | tag; }

set_version() {
    new=$dir/compose.yaml.new.$$
    # Copied first, as that keeps who may read it.
    if ! { cp -p "$dir/compose.yaml" "$new" && sed -E "s#^( *image: *[\"']?ghcr\.io/marmotdata/marmot:)[-0-9A-Za-z._]+#\1$1#" "$dir/compose.yaml" >"$new" &&
        if [ -L "$dir/compose.yaml" ]; then cat "$new" >"$dir/compose.yaml" && rm "$new"; else mv "$new" "$dir/compose.yaml"; fi; } 2>/dev/null; then stop "$cannot_write"; fi
}

# newer A B: A is a later version than B. A version such as 1.2.0-rc.1 comes before 1.2.0.
newer() {
    awk -v a="$1" -v b="$2" 'BEGIN {
        pre_a = index(a, "-"); pre_b = index(b, "-")
        # Numbers stand alone, so that preview10 comes after preview9.
        gsub(/[0-9]+/, "-&-", a); gsub(/[0-9]+/, "-&-", b)
        split(a, x, /[.-]+/); split(b, y, /[.-]+/)
        for (i = 2; i <= 4; i++) if (x[i] + 0 != y[i] + 0) exit !(x[i] + 0 > y[i] + 0)
        if (!pre_a || !pre_b) exit !(pre_b && !pre_a)
        for (i = 5; i <= 9; i++) if (x[i] != y[i]) exit !(x[i] ~ /^[0-9]+$/ && y[i] ~ /^[0-9]+$/ ? x[i] + 0 > y[i] + 0 : x[i] > y[i])
        exit 1
    }'
}

# is_ours FOLDER
is_ours() { grep -q '^# Marmot on your own machine' "$1/compose.yaml" 2>/dev/null; }

make_folder() {
    dir=${MARMOT_DIR:-${HOME:?}/marmot}
    # There is one Marmot of this name on a machine, so the folder it was started from is the one to use.
    project=$(compose_file | sed -n 's/^name: *//p')
    # Marmot's own container is gone while it is upgraded, and the database's still says which folder it is.
    for service in marmot postgres; do
        there=$(docker ps -a --filter "label=com.docker.compose.project=$project" --filter "label=com.docker.compose.service=$service" --format '{{.Label "com.docker.compose.project.working_dir"}}|image: {{.Image}}' 2>/dev/null </dev/null | head -n 1)
        [ -z "$there" ] || break
    done
    lost=''
    if [ -n "$there" ] && is_ours "${there%|*}"; then
        dir=${there%|*}
    elif [ ! -e "$dir/compose.yaml" ]; then
        was=$(say "${there##*|}" | tag)
        if [ -z "$was" ] && docker volume inspect "${project}_database" >/dev/null 2>&1 </dev/null; then
            [ "$word" = upgrade ] || stop "Marmot's data is on this machine, but not the folder that says which version it had. To open it with $(compose_file | version), add -s upgrade to the end of the same line, which saves the database first."
            lost=yes
        fi
    fi
    cannot_write="Nothing could be written into $dir. Either the disk is full or your user may not write there. Put that right and run the same line again."
    if [ ! -e "$dir/compose.yaml" ]; then
        # What an earlier run may have left before it was stopped is fine, anything else is somebody's.
        others=$(find "$dir/" -mindepth 1 -maxdepth 1 ! -name .env ! -name backup ! -name .busy ! -name 'compose.yaml.new*' 2>/dev/null || true)
        [ -z "$others" ] || stop "$dir is already used for something else. Put MARMOT_DIR=another-folder before sh in the line and run it again."
        mkdir -p "$dir" 2>/dev/null || stop "$dir could not be made. Put MARMOT_DIR=another-folder before sh in the line and run it again."
        # Under a name of its own, as somebody may paste the line twice.
        compose_file 2>/dev/null >"$dir/compose.yaml.new.$$" || stop "$cannot_write"
        # Lost data is saved before anything says that it belongs to this version.
        [ -n "$lost" ] || mv "$dir/compose.yaml.new.$$" "$dir/compose.yaml" 2>/dev/null || stop "$cannot_write"
        [ -z "$was" ] || set_version "$was"
    fi
    dir=$(cd "$dir" 2>/dev/null && pwd) || stop "$dir cannot be opened. Put MARMOT_DIR=another-folder before sh in the line and run it again."
    file=$dir/compose.yaml
    if [ -n "$lost" ]; then
        file=$dir/compose.yaml.new.$$
        return
    fi
    is_ours "$dir" || stop "$dir has a compose.yaml that is not Marmot's. Put MARMOT_DIR=another-folder before sh in the line and run it again."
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

# What Enter means when Marmot asks whether it may see Docker: Y or N.
enter=Y

# forget_keys throws away what was typed before a question, as an Enter meant for something else is no yes. It fails where that cannot be done.
forget_keys() {
    keys=$(stty -g 2>/dev/null </dev/tty) && [ -n "$keys" ] || return 1
    gone=yes
    { stty -icanon min 0 time 0 && cat >/dev/null; } 2>/dev/null </dev/tty || gone=''
    stty "$keys" 2>/dev/null </dev/tty || true
    keys=''
    [ -n "$gone" ]
}

# ask_docker sets sees to yes or no. It asks once, and nobody who has no terminal, which counts as no until there is one.
ask_docker() {
    sees=''
    grep -q '^  docker-proxy:' "$file" || return 0
    [ "$(stored MARMOT_SEES_DOCKER)" = - ] || return 0
    { [ -t 1 ] && (: </dev/tty); } 2>/dev/null || return 0
    # Without a place to keep the answer it would be asked for ever.
    [ -w "$dir/.env" ] || { [ ! -e "$dir/.env" ] && [ -w "$dir" ]; } || return 0
    choice=Y/n
    [ "$enter" = Y ] || choice=y/N
    first=yes
    while [ -z "$sees" ]; do
        printf 'Let Marmot see what runs in Docker here? It keeps names, images, ports and folder paths, never passwords or the values of variables. [%s] ' "$choice"
        # After the question, so that a key held down does not slip in between. Where it cannot be done, a yes has to be given twice.
        doubt=''
        if [ -n "$first" ]; then forget_keys || doubt=yes; fi
        first=''
        read -r answer </dev/tty || { say '' && return 0; }
        case "${answer:-$enter}" in
            [Yy] | [Yy][Ee][Ss]) [ -n "$doubt" ] || sees=yes ;;
            [Nn] | [Nn][Oo]) sees=no ;;
        esac
    done
}

# stored NAME: its value in .env in every form that Compose reads, with export, spaces, quotes or a comment, or - without a line for it.
stored() {
    line=$(sed -nE "s/^[[:space:]]*(export[[:space:]]+)?$1[[:space:]]*[=:]/=/p" "$dir/.env" 2>/dev/null | tail -n 1)
    [ -n "$line" ] || line=-
    say "${line#=}" | sed -E 's/[[:space:]]+#.*//' | tr -d "\"'[:space:]"
}

# only_yes makes every stored answer other than 1 an empty one, before Compose reads it, and empties what went with a yes that was taken back.
only_yes() {
    was=$(stored MARMOT_SEES_DOCKER)
    [ "$was" != 1 ] || return 0
    # Without a line for the answer it is asked again, so none is written.
    [ "$was" != - ] || was=''
    case "$was$(stored MARMOT_DOCKER_GID)" in '' | -) return 0 ;; esac
    answer=''
    [ -z "$was" ] || answer='MARMOT_SEES_DOCKER=
'
    [ -z "$was" ] || say "MARMOT_SEES_DOCKER in $dir/.env is 1 for yes and empty for no, so $was counts as no."
    { printf '\n%sMARMOT_DOCKER_GID=\n' "$answer" >>"$dir/.env"; } 2>/dev/null || [ -z "$was" ] || stop "$cannot_write"
}

# use_docker keeps the answer in .env, where Compose finds it at every start.
use_docker() {
    share='' group=''
    socket=/var/run/docker.sock
    if [ "$sees" = yes ]; then
        # Without root Docker has its socket where the command line looks for it. Everywhere else, Docker Desktop too, containers find it at the usual path.
        if docker info --format '{{.SecurityOptions}}' 2>/dev/null </dev/null | grep -q rootless; then
            at=$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null </dev/null || true)
            case "$at" in unix://*) socket=${at#unix://} ;; esac
        fi
        # Compose would read a quote or a dollar in .env in its own way.
        if [ "$(printf '%s|' "$socket" | LC_ALL=C tr -d 'A-Za-z0-9/._-')" != '|' ]; then
            say "Marmot starts without seeing what runs in Docker, as the path of Docker's socket has characters other than letters, digits and / . _ -"
            return
        fi
        # Asked from inside a container, as the group may have another number there.
        group=$(export MARMOT_DOCKER_SOCKET="$socket" && compose run --rm --no-deps -T --entrypoint stat docker-proxy -c %g /var/run/docker.sock) || group=''
        case "$group" in
            '' | *[!0-9]*)
                say "Docker's socket could not be opened, so Marmot starts without seeing what runs here."
                return
                ;;
        esac
        share=1
    fi
    { printf '\nMARMOT_SEES_DOCKER=%s\nMARMOT_DOCKER_GID=%s\nMARMOT_DOCKER_SOCKET=%s\n' "$share" "$group" "$socket" >>"$dir/.env"; } 2>/dev/null || stop "$cannot_write"
    # A Marmot that changes is made anew, never replaced.
    if [ -n "$known" ] && [ -n "$share" ]; then stopped=yes; fi
}

# start waits until Marmot is ready. When what reads Docker does not start, that is no reason for Marmot not to.
start() { compose up -d --wait || healthy marmot || { [ -n "$share" ] && compose up -d --wait marmot; }; }

# look sets known when we have containers, running when one is up or trying to be, failed when one has been failing, and aside to the one that reads Docker, which may fail without Marmot being any worse for it.
look() {
    known='' running='' failed='' aside=''
    if grep -q '^  docker-proxy:' "$file"; then aside=$(compose ps -aq docker-proxy 2>/dev/null || true); fi
    for id in $(compose ps -aq 2>/dev/null); do
        known=yes
        [ "$id" != "$aside" ] || continue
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

# get_image VERSION: before anything is stopped or changed.
get_image() {
    image=ghcr.io/marmotdata/marmot:$1
    docker image inspect "$image" >/dev/null 2>&1 </dev/null || docker pull "$image" </dev/null || stop "Marmot $1 could not be downloaded, so nothing was changed. Check the internet connection and run the same line again."
}

# hold keeps a second run of this script out until this one has ended.
hold() {
    if ! (set -C && echo $$ >"$dir/.busy") 2>/dev/null; then
        other=$(cat "$dir/.busy" 2>/dev/null || true)
        if [ -n "$other" ] && kill -0 "$other" 2>/dev/null; then stop "Marmot is already being started by this line in another window. Wait until that has ended. If there is no other window, delete $dir/.busy and run the same line again."; fi
        # Starting Marmot writes nothing, so a folder that belongs to another user is no reason not to.
        { echo $$ >"$dir/.busy"; } 2>/dev/null || { [ -z "$word" ] && return; } || stop "$cannot_write"
    fi
    held=yes
}

# unpick: Compose stopped while it replaced a container leaves one with a number before its name, and then waits for ever. The data is in volumes and stays.
unpick() {
    if docker ps -a --filter "label=com.docker.compose.project=$project" --format '{{.Names}}' 2>/dev/null </dev/null | grep -Eq '^[0-9a-f]{12}_'; then compose rm -sf >/dev/null 2>&1 || true; fi
}

# clear_marmot: so that Compose makes a container and never replaces one, as being stopped in the middle of that is what it cannot get over.
clear_marmot() { compose rm -sf init marmot >/dev/null 2>&1; }

# finish runs however this script ends.
finish() {
    code=$?
    trap - EXIT
    trap '' HUP
    if [ -n "$keys" ]; then
        # A second Ctrl-C would leave the terminal as it is.
        trap '' INT
        stty "$keys" 2>/dev/null </dev/tty || true
        trap 'exit 130' INT
    fi
    # Never the newer version on the older data, which is what a way back stopped in the middle can leave.
    if [ -n "$stopped" ] && [ -z "$lost" ] && [ ! -e "$dir/backup/going-back" ]; then
        # Docker may still be busy with what was stopped.
        for wait in 1 2 3 0; do
            clear_marmot
            if compose up -d marmot >/dev/null 2>&1; then break; fi
            sleep "$wait"
        done
    fi
    if [ -n "$held" ]; then rm -f "$dir/.busy" "$dir/compose.yaml.new.$$" 2>/dev/null || true; fi
    exit "$code"
}

# remember NAME LINE...: a file in backup, whole or not at all.
remember() {
    to=$dir/backup/$1
    shift
    { printf '%s\n' "$@" >"$to.new" && mv "$to.new" "$to"; } 2>/dev/null || stop "$cannot_write"
}

# going-back goes first, as without last there would be no going on with it.
forget() { rm -f "$dir/backup/going-back" "$dir/backup/last" "$dir/backup/trying" 2>/dev/null || true; }

# save_database VERSION: into backup, readable by its owner only, with Marmot stopped so that nothing is written after it.
save_database() {
    case "$settings" in *MARMOT_DATABASE_NAME:*) own=yes ;; *'MARMOT_DATABASE_HOST: postgres
'*) own='' ;; *) own=yes ;; esac
    [ -z "$own" ] || stop "$dir/compose.yaml names a database of its own, which this line cannot save, so nothing was changed. Save it yourself and change Marmot's version there."
    now=$(date '+%Y-%m-%d %H:%M')
    saved=$dir/backup/marmot-$1-$(date +%Y%m%d-%H%M%S).dump
    (umask 077 && mkdir -p "$dir/backup" && rm -f "$dir"/backup/*.part && : >"$saved.part") 2>/dev/null || stop "Nothing could be written into $dir/backup, so nothing was changed. Either the disk is full or the folder belongs to another user. Put that right and run the same line again."
    stopped=yes
    clear_marmot || stop "Marmot could not be stopped, so nothing was changed. Run the same line again."
    if [ -n "$failed" ]; then compose rm -sf >/dev/null 2>&1 || true; fi
    if ! compose up -d --wait postgres && ! healthy postgres; then stop "$(why)"; fi
    # Read back whole, as a full disk can cut it short.
    if ! { compose exec -T postgres pg_dump -U marmot -Fc marmot >"$saved.part" &&
        compose_reading exec -T postgres pg_restore -f /dev/null <"$saved.part" && mv "$saved.part" "$saved"; }; then
        rm -f "$saved.part" 2>/dev/null || true
        stop "The database could not be saved into $dir/backup, and the lines above say why, so nothing was changed. Put that right and run the same line again."
    fi
    # On the disk itself before anything is changed, should the power go.
    sync
    say "The database as it was is saved in $saved"
}

upgrade() {
    get_image "$offered"
    say "Upgrading Marmot from $have to $offered."
    if healthy marmot; then rm -f "$dir/backup/trying" 2>/dev/null || true; fi
    save_database "$have"
    # A version that never got ready is not one to go back to, so the way back stays the one from before it.
    if [ ! -e "$dir/backup/trying" ] || [ ! -e "$dir/backup/last" ]; then
        remember last "$have" "$saved" "$now"
        remember trying "$offered"
    fi
    set_version "$offered"
}

sql() { compose exec -T postgres psql -U marmot -d postgres -q -v ON_ERROR_STOP=1 -c 'SET client_min_messages = warning' "$@"; }

go_back() {
    [ ! -d "$dir/backup" ] || [ -x "$dir/backup" ] || stop "$dir/backup cannot be opened, as it belongs to another user. Put that right and run the same line again."
    { read -r was && read -r before && read -r day; } 2>/dev/null <"$dir/backup/last" || stop "There is no upgrade to go back from."
    [ -r "$before" ] || stop "$before is gone, so Marmot cannot go back to $was."
    get_image "$was"
    say "Going back to Marmot $was with the data it had on $day."
    # What an earlier try saved. Somebody may have used Marmot since then, so what there is now is saved as well.
    kept=$(cat "$dir/backup/going-back" 2>/dev/null || true)
    save_database "$have"
    # Beside the database there is, which gives way only once this one is complete.
    if ! { sql -c 'DROP DATABASE IF EXISTS marmot_before' -c 'CREATE DATABASE marmot_before' &&
        compose_reading exec -T postgres pg_restore -U marmot -d marmot_before --exit-on-error <"$before"; }; then
        [ ! -e "$dir/backup/going-back" ] || stop "Marmot has not gone back yet, and the lines above say why. Put that right and run the same line again."
        stop "The database from before the upgrade could not be put back, and the lines above say why, so Marmot is still at $have with all it had."
    fi
    kept=${kept:+$kept and }$saved
    again=''
    if [ -e "$dir/backup/going-back" ]; then again=yes; fi
    remember going-back "$kept"
    sql -c 'DROP DATABASE IF EXISTS marmot_replaced' -c BEGIN -c 'ALTER DATABASE marmot RENAME TO marmot_replaced' -c 'ALTER DATABASE marmot_before RENAME TO marmot' -c COMMIT || {
        # Both databases still there under their own names is a swap that never happened, so Marmot can go on as it was.
        if [ -z "$again" ] && [ "$(sql -tA -c "SELECT count(*) FROM pg_database WHERE datname IN ('marmot', 'marmot_before')" 2>/dev/null)" = 2 ]; then rm -f "$dir/backup/going-back"; fi
        stop "Marmot has not gone back yet, and the lines above say why. Put that right and run the same line again."
    }
    set_version "$was"
    forget
    say "What was added to Marmot since then is no longer in it, but is kept in $kept"
    sql -c 'DROP DATABASE marmot_replaced' || true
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
    word=${1:-}
    case "$word" in '' | upgrade | back) ;; *) stop "This line can end in -s upgrade, in -s back or in neither, and not in $word." ;; esac
    # Settings meant for another project would send Compose to the wrong place.
    unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES CDPATH MARMOT_SEES_DOCKER MARMOT_DOCKER_GID MARMOT_DOCKER_SOCKET MARMOT_DOCKER_LEVEL
    trap 'say "Stopped. Marmot may still go on starting by itself. Run the same line again to open it." >&2; exit 130' INT TERM
    # A closed window, which not every shell counts as an end that finish is for.
    trap 'exit 129' HUP
    held='' stopped='' lost='' keys=''
    trap finish EXIT
    check_docker
    make_folder
    hold
    only_yes
    look
    choose_port
    unpick
    sees=''
    [ -n "$word" ] || ask_docker
    offered=$(compose_file | version)
    have=$(version <"$file")
    # By Docker's own clock, which may not be this machine's.
    began=$(docker info --format '{{.SystemTime}}' 2>/dev/null </dev/null || true)
    if [ -e "$dir/backup/going-back" ]; then
        [ "$word" = back ] || say "Going back to the version before was stopped in the middle, so that comes first."
        word=back
    elif [ -n "$have" ] && [ "$(head -n 1 "$dir/backup/last" 2>/dev/null)" = "$have" ]; then
        # The upgrade was stopped before it changed anything.
        forget
    fi
    case "$word" in
        upgrade)
            [ -n "$offered" ] || stop "This line carries no version to upgrade to."
            [ -n "$have" ] || stop "$dir/compose.yaml names a Marmot of its own, so save the database and change the version there."
            ! newer "$have" "$offered" || stop "Marmot is at $have, which is newer than the $offered of this line, and it cannot go to an older version."
            if [ -n "$lost" ]; then
                save_database unknown
                { mv "$file" "$dir/compose.yaml"; } 2>/dev/null || stop "$cannot_write"
                file=$dir/compose.yaml lost=''
            elif newer "$offered" "$have"; then
                upgrade
            else
                say "Marmot is already at $have."
            fi
            ;;
        back) go_back ;;
    esac
    if [ -n "$known" ]; then say "Starting Marmot."; else say "Starting Marmot. The first time takes a minute or two."; fi
    share=''
    case "$settings" in *'MARMOT_DOCKER_ENDPOINT: unix:'*) share=1 ;; esac
    if [ -n "$sees" ]; then use_docker; fi
    # The yes was taken back, or its line is gone from .env.
    if [ -z "$share" ] && [ -n "$aside" ]; then stopped=yes; fi
    # Saving the database made init from the version before.
    if [ -n "$stopped" ]; then
        clear_marmot || true
        if [ -n "$aside" ]; then compose rm -sf docker-proxy >/dev/null 2>&1 || true; fi
    fi
    # Compose leaves a container that waits to be restarted as it is, so one that has been failing is made anew. The data is in volumes and stays.
    if [ -n "$failed" ]; then compose rm -sf >/dev/null 2>&1 || true; fi
    if ! start; then
        stopped=''
        said=$(why)
        [ ! -e "$dir/backup/trying" ] || [ ! -e "$dir/backup/last" ] || said="$said To go back to $(head -n 1 "$dir/backup/last") as it was before the upgrade, end the line with -s back instead."
        stop "$said"
    fi
    stopped=''
    rm -f "$dir/backup/trying" 2>/dev/null || true
    if [ -z "$share" ] && [ -n "$aside" ] && [ -n "$(compose ps -aq docker-proxy 2>/dev/null)" ]; then
        say "Marmot can still see what runs in Docker, because what reads it could not be removed. To remove it, run this, or the same line again: docker rm -f $aside" >&2
    fi
    said=$(compose exec -T marmot marmot setup-link) || stop "Marmot runs at http://127.0.0.1:$port, but gave no link to set it up. Run the same line again."
    say ''
    say "$said"
    if [ -n "${SSH_CONNECTION:-}" ]; then
        say "To open it on your own computer, log in from there once more with this added to your ssh command: -L $port:127.0.0.1:$port"
    fi
    if [ -n "$offered" ] && [ -n "$have" ] && [ -z "$word" ] && newer "$offered" "$have"; then
        say "Marmot $offered is out and this is $have: to upgrade, add -s upgrade to the end of the same line."
    fi
    open_browser "${said##* }"
}

# On the last line, so that half a download does nothing.
main "$@"
