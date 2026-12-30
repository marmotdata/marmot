# kubernetes

The service is a real k3s control plane (`rancher/k3s:v1.37.4-k3s1`, pinned in `compose.yml`) in its own container. It
runs with `--disable-agent` and with Traefik, the service load balancer, metrics-server, local-path and CoreDNS
disabled. Nothing is ever scheduled or pulled. The kubelet is left out because the fixture runs no pods, and a nested
kubelet fails on Docker hosts with user namespaces or cgroup v2.

`fixture/seed.yaml` is applied with `kubectl` and creates:

- two namespaces;
- a deployment marked as Helm marks a release, a stateful set, two headless services and a suspended cron job in `e2e-shop`;
- a two-container deployment in `e2e-ops`;
- a service account bound to the built-in `view` role, whose token the plugin uses with the server CA.

`fixture/remove.sh` deletes the `e2e-ops` deployment, and `fixture/break.sh` relabels `web`.

Before the run, the test waits until the token can read the namespaces and workloads. A fresh cluster applies a new
role binding a moment late, and the plugin skips a namespace it cannot read, so without the wait a slow start would
look like missing assets.
