#!/usr/bin/env bash
# Runs the fail-closed HTTPS proxy that SaaS plugin tests point Marmot's plugins at: WireMock in browser-proxying mode, decrypting every CONNECT with a test CA generated here, answering only from mappings the tests load and returning 599 for anything else. Nothing is ever forwarded to the internet.
#
#   proxy.sh up      generate a CA, start the proxy and write .stack[-<name>]/proxy.env (KEY=VALUE lines for E2E_EXTRA_ENV)
#   proxy.sh down    stop the proxy and remove the CA
#   proxy.sh env     print the path of proxy.env
#
# Env (optional):
#   E2E_STACK_NAME   the stack this proxy serves (its files go in stack/.stack-<name>/)
#   E2E_PORT         the stack's Marmot port; the proxy listens on E2E_PORT+5 unless E2E_PROXY_PORT is set
#   E2E_PROXY_PORT   the proxy port on 127.0.0.1
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
e2e="$(cd "$here/../.." && pwd)"
name="${E2E_STACK_NAME:-}"
stack="$e2e/stack/.stack${name:+-$name}"
dir="$stack/proxy"
envfile="$stack/proxy.env"
container="marmot-e2e-proxy${name:+-$name}"
port="${E2E_PROXY_PORT:-$(( ${E2E_PORT:-18080} + 5 ))}"
image="wiremock/wiremock@sha256:0d4ecb3e4dc8213fd7a4d37d6a78f6e6b553a6d2e15bd51b0999781282ac61b3" # wiremock/wiremock:3.13.2
system_cas="${E2E_SYSTEM_CAS:-/etc/ssl/certs/ca-certificates.crt}"

log() { printf '[proxy] %s\n' "$*" >&2; }

down() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  rm -rf "$dir" "$envfile"
}

up() {
  down
  mkdir -p "$dir"
  # A fresh CA per proxy start, valid for two days, so no private key is ever checked in or reused.
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=Marmot e2e test CA" \
    -addext "basicConstraints=critical,CA:true" -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -keyout "$dir/ca.key" -out "$dir/ca.crt" 2>/dev/null
  openssl pkcs12 -export -inkey "$dir/ca.key" -in "$dir/ca.crt" -name wiremock-ca -out "$dir/ca.p12" -passout pass:e2e-proxy
  chmod 644 "$dir/ca.p12" "$dir/ca.crt"
  cat "$system_cas" "$dir/ca.crt" > "$dir/bundle.pem"

  log "starting $container on 127.0.0.1:$port"
  # WireMock generates per-host certificates with JDK internals, hence the exports. --dns 127.0.0.1 means the proxy cannot resolve any real host even if a request somehow escaped the catch-all. The canary host points back at the proxy itself, so the self-test sees any forwarded request as a second entry in the journal.
  docker run -d --name "$container" --memory 512m --dns 127.0.0.1 \
    --add-host e2e-canary.test:127.0.0.1 \
    -e JAVA_OPTS="--add-exports=java.base/sun.security.x509=ALL-UNNAMED --add-exports=java.base/sun.security.ssl=ALL-UNNAMED -Xmx256m" \
    -p "127.0.0.1:$port:8080" \
    -v "$here/mappings:/home/wiremock/mappings:ro" \
    -v "$dir/ca.p12:/ca/ca.p12:ro" \
    "$image" --port 8080 --enable-browser-proxying \
    --ca-keystore /ca/ca.p12 --ca-keystore-type PKCS12 --ca-keystore-password e2e-proxy \
    --max-request-journal-entries 5000 --disable-banner >/dev/null

  local ready=""
  for _ in $(seq 1 60); do
    if curl -sf -o /dev/null "http://127.0.0.1:$port/__admin/health"; then ready=1; break; fi
    sleep 1
  done
  [[ -n "$ready" ]] || { log "proxy did not answer"; docker logs --tail 30 "$container" >&2; return 1; }

  cat > "$envfile" <<ENV
HTTPS_PROXY=http://127.0.0.1:$port
HTTP_PROXY=http://127.0.0.1:$port
https_proxy=http://127.0.0.1:$port
http_proxy=http://127.0.0.1:$port
NO_PROXY=127.0.0.1,localhost
no_proxy=127.0.0.1,localhost
SSL_CERT_FILE=$dir/bundle.pem
E2E_PROXY_URL=http://127.0.0.1:$port
E2E_PROXY_CA=$dir/ca.crt
ENV
  log "proxy is at http://127.0.0.1:$port; pass E2E_EXTRA_ENV=$envfile to stack.sh up"
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  env) echo "$envfile" ;;
  *) echo "usage: $0 up|down|env" >&2; exit 2 ;;
esac
