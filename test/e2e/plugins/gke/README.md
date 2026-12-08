# gke fake

The gke plugin has no endpoint setting: it fetches a Google token from the service account key's `token_uri`, reads the cluster from the GKE management API on `container.googleapis.com`, then talks to the cluster's own API server. The test therefore needs the stack's fail-closed HTTPS proxy (`test/e2e/fakes/proxy`): start it with `fakes/proxy/proxy.sh up` and pass its `proxy.env` to `stack.sh up` through `E2E_EXTRA_ENV`. The test skips as SKIP-INFRA unless the running Marmot has that `HTTPS_PROXY`, so the throwaway key can never reach Google.

| Mapping | What it answers | Source |
|---|---|---|
| `fixture/mappings/token.json` | `POST https://oauth2.googleapis.com/token` with a fixed access token | Google OAuth 2.0 service account flow (JWT bearer grant) |
| `fixture/mappings/cluster.json` | `GET https://container.googleapis.com/v1/projects/e2e-project/locations/europe-west2/clusters/e2e-cluster` | `container.projects.locations.clusters.get`, Kubernetes Engine API v1 discovery document `https://container.googleapis.com/$discovery/rest?version=v1`, revision `20261027`, vendored in `google.golang.org/api@v0.314.0/container/v1/container-api.json`; only `name`, `location`, `status`, `endpoint`, `masterAuth.clusterCaCertificate` and `currentMasterVersion` are set |

The cluster mapping's `endpoint` and CA are filled in at run time from the k3s container in `compose.yml`, whose API server accepts the fake access token through `fixture/tokens.csv`. Every other request to those hosts gets the proxy's 599 catch-all, and the test fails if the plugin made any (`Proxy.RequireAllMatched`).
