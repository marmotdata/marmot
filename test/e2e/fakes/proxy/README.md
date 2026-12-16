# Fail-closed HTTPS proxy for SaaS fakes

Some plugins (slack, discord, notion, linear, googledrive, gke and others) have no base-URL setting, so they always
call the vendor's real host. Plugins inherit Marmot's environment minus `MARMOT_*` (plugin-sdk `host.go`). Starting
Marmot with `HTTPS_PROXY` and an `SSL_CERT_FILE` that trusts a test CA therefore sends those calls to a local
WireMock (`wiremock/wiremock:3.13.2`, pinned by digest in `proxy.sh`) running in browser-proxying mode. WireMock
decrypts each CONNECT with a certificate it signs for that host and answers only from mappings the tests load.

It fails closed in three ways:

- A catch-all mapping (`mappings/catch-all.json`, priority 1000, id `e2e00000-0000-4000-8000-000000000599`) answers
  599 to anything no test mapped, so WireMock never falls through to forwarding.
- The container runs with `--dns 127.0.0.1`, so it cannot resolve a real host even if something were forwarded.
- `harness.Proxy.Load` refuses mappings that use `proxyBaseUrl` and mappings without `request.host`.

## Use

```
export E2E_STACK_NAME=saas E2E_PORT=18150 E2E_METRICS_PORT=19150 E2E_DB_PORT=55550
./fakes/proxy/proxy.sh up                     # listens on 127.0.0.1:$((E2E_PORT+5)) unless E2E_PROXY_PORT is set
E2E_EXTRA_ENV=$(./fakes/proxy/proxy.sh env) E2E_PLUGINS=slack ./stack/stack.sh up
...
./stack/stack.sh down && ./fakes/proxy/proxy.sh down
```

`proxy.sh up` creates a new CA for each start (valid for two days; nothing is checked in). It writes
`stack/.stack[-<name>]/proxy/` (CA and bundle) and `stack/.stack[-<name>]/proxy.env`, which holds `HTTPS_PROXY`,
`HTTP_PROXY`, `NO_PROXY=127.0.0.1,localhost`, `SSL_CERT_FILE` (the system CAs plus the test CA), `E2E_PROXY_URL` and
`E2E_PROXY_CA`. Fixtures on 127.0.0.1 bypass the proxy. Restart Marmot whenever you restart the proxy, because the CA
changes.

In a test:

```go
px := harness.NewProxy(t)                                    // SKIP-INFRA when the stack has no proxy
px.Load(t, fx.Path("fixture/mappings"), map[string]string{}) // removed again when the test ends
// ... run the plugin ...
px.RequireAllMatched(t, "slack.com")                         // fails if the plugin called an unmapped endpoint
```

Each mapping must match `request.host` (WireMock 3 host matcher) so tests can share one proxy side by side. A file
holds either one mapping or `{"mappings": [...]}`, and `${NAME}` is replaced from the vars map.

## Self-test

`MARMOT_E2E_TARGET=$PWD/stack/.stack-saas/env GOWORK=off go test -tags e2e -count=1 ./fakes/proxy/` makes these checks:

- A deliberate forwarding mapping to the canary host (which resolves to the proxy itself) does land. This is the
  positive control.
- An unmapped request to the canary gets 599 and shows up exactly once in the journal, so it was not forwarded.
- Unmapped HTTPS and HTTP requests to real hosts get 599.
- A client that trusts only the system CAs fails the TLS handshake, which proves the proxy intercepts rather than
  tunnels.

Deleting the catch-all at runtime makes every check fail.
