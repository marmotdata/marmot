---
title: Install community plugins
description: Turn on community plugins, review and approve one, let its pipelines reach local hosts and files, and run it from the server, the CLI or Kubernetes.
---

import { Steps, Step, TipBox } from '@site/src/components/Steps';
import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Install community plugins

<TipBox variant="warning">

Community plugins are published by their authors, not the Marmot project. The Marmot project does not review, maintain or support them and is not responsible for what they do. Marmot checks each release's signature and runs it in a sandbox, but read its permissions and source before you install it.

</TipBox>

Turn on [community plugins](../Plugins/community-plugins.md), approve one at an exact version and run it in a pipeline. Marmot connects out to the plugin registry (`https://plugins.marmotdata.io` by default) to read its listing, and to the plugin's image registry, such as `ghcr.io`, to download it. The plugin opens no connection of its own: Marmot opens each one for it, out to the hosts it declared, and nothing connects in to Marmot or to the plugin.

## Before you start

- Marmot runs on Linux 5.13 or later with Landlock enabled, on macOS, or in Marmot's Docker image.
- You can change Marmot's configuration and restart it.
- You have `plugins:manage` to approve plugins, which only the admin role has, and `ingestion:manage` to create pipelines.

<Steps>
  <Step title="Turn on community plugins">

Community plugins are off until an operator turns them on. Set `plugins.community.enabled`:

```yaml
plugins:
  community:
    enabled: true
```

With the Helm chart, set the same under `config:`, or set `MARMOT_PLUGINS_COMMUNITY_ENABLED=true`. Restart Marmot. It runs a self-test of the sandbox at startup and refuses to turn community plugins on where it fails, saying what the machine is missing.

Until then, **Settings**, **Plugins**, **Community** says they are turned off:

<ThemedImg
  lightSrc="/img/community-disabled-light.png"
  darkSrc="/img/community-disabled-dark.png"
  alt="The Community tab of Settings, Plugins, saying community plugins are turned off and naming the plugins.community.enabled setting"
  size="panel"
/>

  </Step>
  <Step title="Review and approve a plugin">

Approving a plugin approves exactly the version and permissions you review. If the plugin changes before Marmot installs it, the approval is refused.

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Open **Settings**, **Plugins** and select the **Community** tab.
2. Select the plugin under **Plugin registry**, such as **Warehouse**. For a plugin the registry doesn't list, select **Install by reference**. Enter its image and the GitHub repository that signs it.
3. Read **What it can do** and **Check before approving**, then select **Approve and install**.

The registry's community plugins on the **Community** tab:

<ThemedImg
  lightSrc="/img/community-settings-browse-light.png"
  darkSrc="/img/community-settings-browse-dark.png"
  alt="The Community tab listing plugins from the registry, with Kelp's Warehouse plugin and its Community tier"
  size="window"
/>

The review of `kelp-data/warehouse`:

<ThemedImg
  lightSrc="/img/community-install-review-light.png"
  darkSrc="/img/community-install-review-dark.png"
  alt="The review of the Warehouse plugin by kelp-data, showing the publisher, a verified signature, its digest and that it connects to the host set in each pipeline"
  size="panel"
/>

  </TabItem>
  <TabItem value="cli" label="CLI">

Show the review, then approve:

```bash
marmot plugins install kelp-data/warehouse
```

For a plugin the registry doesn't list, name its image and the repository that signs it:

```bash
marmot plugins install \
  ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0 \
  --identity github.com/kelp-data/marmot-plugin-warehouse
```

`marmot plugins info` and `marmot plugins verify` show the same review without approving. `--yes` approves without asking.

  </TabItem>
</Tabs>

  </Step>
  <Step title="Create a pipeline">

Create a pipeline the way you would for a core plugin; see [create a pipeline in the UI](../Populating/UI.md). The plugin's source name is its ID, `kelp-data/warehouse`. If the pipeline's settings point the plugin at a private endpoint or a local path, Marmot asks once when you save it; see [Allow local hosts and files](#allow-local-hosts-and-files).

  </Step>
  <Step title="Run it">

Run the pipeline. Each call starts the plugin in the sandbox with the approved permissions. A run that a limit or a refusal stops fails as a whole and says why.

A pipeline whose run needs a host allowed first:

<ThemedImg
  lightSrc="/img/community-run-page-light.png"
  darkSrc="/img/community-run-page-dark.png"
  alt="The kelp-warehouse pipeline page saying the pipeline needs approval to connect to a host, with a Review and allow button"
  size="window"
/>

  </Step>
</Steps>

## Allow local hosts and files

A community plugin reaches a public host its permissions name with no more questions. A plugin whose review says **Can connect to any host on the public internet** reaches every public host that way, and a private one once you allow it. A private, local or loopback endpoint, a Unix socket or a local file needs the pipeline's owner to allow it once, for that pipeline. Marmot keeps the answer, with who gave it and when, until the pipeline's settings name something else. Scheduled runs use the stored answer.

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Save the pipeline. When its settings name something to allow, Marmot asks, such as **This pipeline connects to localhost:5432. Allow?**
2. Select **Allow and create pipeline**, or **Allow and save changes** when editing.

The question when saving a pipeline that connects to a database on the same machine:

<ThemedImg
  lightSrc="/img/community-wizard-allow-host-light.png"
  darkSrc="/img/community-wizard-allow-host-dark.png"
  alt="The pipeline form asking This pipeline connects to localhost:5432. Allow? with the Allow and create pipeline button"
  size="dialog"
/>

A pipeline whose runs stopped for a missing allowance says **Pipeline kelp-warehouse needs approval to connect to localhost:5432** on its page, with **Review and allow**.

  </TabItem>
  <TabItem value="cli" label="CLI">

On a terminal, the first `marmot ingest` asks once and saves the answer to the pipeline. Without a terminal, such as in CI or cron, allow exactly the endpoints and paths on the command line:

```bash
marmot ingest -c warehouse.yaml \
  --allow-host localhost:5432 \
  --allow-path /data/kelp.duckdb
```

Or keep them in the pipeline file, so they are reviewed with it:

```yaml
name: kelp-warehouse
allow:
  hosts: ["localhost:5432", "unix:/var/run/postgresql/.s.PGSQL.5432"]
  paths: ["/data/kelp.duckdb"]
runs:
  - kelp-data/warehouse:
      host: localhost
      path: /data/kelp.duckdb
```

`--yes` allows exactly what the settings name. A run that needs an allowance it doesn't have fails before the plugin starts, and the error gives the exact flag and `allow:` line.

  </TabItem>
</Tabs>

Allowances are kept under the pipeline's name. Renaming a pipeline doesn't carry them over, so the renamed pipeline asks again; allow its endpoints and paths again when you save it.

Hosts are `host:port`, sockets `unix:` and an absolute path, and paths absolute. Marmot never allows a link-local or cloud metadata address, Marmot's own API, database, search backend, metrics port or egress proxy, or Marmot's own directories, whatever is confirmed. The sockets of Docker, containerd, Podman, CRI-O, systemd and the system bus can't be allowed, and nor can `/run` or `/var/run` as a whole; allow the data source's own socket instead. An operator who sets `plugins.community.allow_private_hosts: false` allows no private endpoint at all.

## Update a plugin

Marmot never updates a community plugin on its own. The **Community** tab shows **Update available** on a plugin with a newer version. A version that asks for nothing more and has no warnings updates with **Update to** the version. Any other version opens a review, of only what it adds when it asks for more, and needs **Approve update**. A version that isn't newer than the approved one is refused unless you approve it from its review.

The review of an update that adds a host:

<ThemedImg
  lightSrc="/img/community-update-diff-light.png"
  darkSrc="/img/community-update-diff-dark.png"
  alt="The review of the update of the Warehouse plugin, with What this version adds listing a new host it connects to"
  size="panel"
/>

From the CLI, `marmot plugins update kelp-data/warehouse` shows the same and approves exactly that version. Add `--allow-downgrade` to go back to an older version. `marmot plugins remove kelp-data/warehouse` removes a plugin and every pipeline's allowances for it.

## Set up a plugin's sign-in

A plugin can declare an OAuth sign-in that Marmot runs for it. Register an OAuth app once per plugin, then each pipeline's owner signs in from the pipeline form:

1. At the provider, create an OAuth app with the **Redirect URI** Marmot shows: `https://marmot.example.com/api/v1/integrations/oauth/callback`.
2. In Marmot, open **Settings**, **Integrations**, **Community plugin sign-ins**.
3. Enter the app's **Client ID** and **Client secret** and select **Save sign-in app**.

The pipeline form then shows **Sign in with** the provider for that setting. Marmot keeps the client secret and the refresh token encrypted and gives the plugin only a fresh access token before each run. Sign-in needs `server.encryption_key`. A connection belongs to the first pipeline that runs with it, so a copied pipeline signs in again. The token URL must be on a public address. Replacing or removing the app, or removing the plugin, ends its connections. A plugin that declares the GitHub sign-in uses [GitHub connect](github-app.md), limited to the repositories chosen for the pipeline.

Marmot decides from the pipeline's own settings whether a plugin signs in with [Marmot's identity](../workload-identity.md), never from the plugin's check of them. A pipeline signs in to AWS, Google Cloud or Azure with it when its settings fill in that cloud's method, such as a role ARN and region, and Marmot sets the audience. For any other system, choose **Marmot's identity** on the pipeline form, which stores `audience` in the settings.

## Run community plugins in Kubernetes

A [Run](../Populating/Operator.md#community-plugins) can name a community plugin once the Marmot server has approved it. `marmot ingest` in the pod installs exactly the approved version and runs it in the sandbox, so the node must pass the sandbox self-test. A Run is non-interactive: allowances come from the pipeline's record on the server, and `spec.allow` adds to them. The pod applies the `plugins.community` settings it is given as environment variables, not the server's; see [Settings](#settings).

Inside a pod, `localhost` is the pod itself. The machine the cluster runs on is a private address like any other, and a local file is a file mounted into the pod. This walkthrough uses a local [kind](https://kind.sigs.k8s.io) cluster.

<Steps>
  <Step title="Install Marmot with the operator">

Create a cluster:

```bash
kind create cluster --name marmot
```

Install Marmot with [Helm](../Deploy/Helm.md), with these values:

```yaml
operator:
  enabled: true
config:
  plugins:
    community:
      enabled: true
```

Then sign the CLI in to that Marmot and approve the plugin with `marmot plugins install kelp-data/warehouse`.

  </Step>
  <Step title="Allow a host on your machine">

A service on your machine is reached from a kind pod through the gateway of kind's Docker network. Find its address:

```bash
docker network inspect kind \
  --format '{{range .IPAM.Config}}{{.Gateway}} {{end}}'
```

Use the IPv4 address it prints, such as `172.18.0.1`, and make the service listen on it or on `0.0.0.0`. Allow it on the Run:

```yaml
apiVersion: runs.marmotdata.io/v1alpha1
kind: Run
metadata:
  name: kelp-warehouse
spec:
  allow:
    hosts: ["172.18.0.1:8000"]
  runs:
    - kelp-data/warehouse:
        url: http://172.18.0.1:8000
```

  </Step>
  <Step title="Mount a DuckDB file from a claim">

kind's `standard` storage class keeps a PersistentVolumeClaim's files on the node. Create a claim and a short-lived pod that mounts it, saved as `lakehouse.yaml`:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: kelp-lakehouse
spec:
  accessModes: ["ReadWriteOnce"]
  storageClassName: standard
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: kelp-lakehouse-copy
spec:
  containers:
    - name: copy
      image: busybox:1.37
      command: ["sleep", "3600"]
      volumeMounts:
        - name: lakehouse
          mountPath: /data
  volumes:
    - name: lakehouse
      persistentVolumeClaim:
        claimName: kelp-lakehouse
```

Apply it, copy the DuckDB file onto the claim through the pod, then delete the pod:

```bash
kubectl apply -f lakehouse.yaml
kubectl wait --for=condition=Ready pod/kelp-lakehouse-copy
kubectl cp kelp.duckdb kelp-lakehouse-copy:/data/kelp.duckdb
kubectl delete pod kelp-lakehouse-copy
```

Mount the claim on the Run and allow the path. A claim mounts only at `/data`, `/mnt` or a path under one of them:

```yaml
spec:
  volumes:
    - name: lakehouse
      persistentVolumeClaim:
        claimName: kelp-lakehouse
      mountPath: /data
  allow:
    paths: ["/data/kelp.duckdb"]
  runs:
    - kelp-data/lakehouse:
        path: /data/kelp.duckdb
```

The claim is mounted read-only, which suits a plugin that only reads the file. A plugin whose permissions let it change the file needs `readOnly: false` under `persistentVolumeClaim`; on a read-only mount it is refused before it starts. Mounting the claim allows nothing by itself: the plugin opens only the paths `allow` or the pipeline's saved allowances name.

  </Step>
  <Step title="Check the sandbox on the node">

Apply the Run and read its conditions:

```bash
kubectl get run kelp-warehouse \
  -o jsonpath='{.status.conditions}'
```

`SandboxReady` is `True` once a run has passed the self-test. When the node fails it, `SandboxReady` is `False` with reason `SandboxSelfTestFailed`, the Job fails at once with exit code 12 and the pod's log says what the node is missing.

  </Step>
</Steps>

The operator creates no NetworkPolicy for Run pods. You can add your own to limit where a Run's pods connect, but whether it is enforced depends on the cluster's network plugin: some don't enforce NetworkPolicy at all. The sandbox and Marmot's checks of each connection inside the pod apply either way.

## Best-effort limits

Marmot holds each plugin process to its memory, process and CPU limits. With a delegated cgroup v2 it gives every plugin process a cgroup of its own, and the kernel holds the plugin to its limits exactly. Without one the limits are best-effort: Marmot measures what the plugin uses and stops it once what it measures is over a limit, and the kernel caps the plugin's data segment at twice its memory limit plus 512MiB. CPU isn't limited.

Best-effort limits leave out what Marmot can't measure, and a plugin isn't stopped for it:

- A memory file, or a deleted file in its scratch directory, that the plugin holds only through a mapping, unless Marmot has `CAP_CHECKPOINT_RESTORE` or `CAP_SYS_ADMIN`.
- Memory files and deleted files the plugin holds open, when Marmot runs as root without `CAP_SYS_PTRACE`, as in Docker's default capabilities.
- A directory in its scratch directory that Marmot may not list. Marmot always measures the scratch directory itself, so this applies with a cgroup too.

The sandbox is the same either way: seccomp, Landlock, the process rlimits and the checks on every connection don't depend on a cgroup.

Marmot logs `Plugin limits are best-effort on this host` once at startup, with the reason and the fix. The **Community** tab in **Settings**, **Plugins** shows the same line, and `marmot plugins dev` prints it before the first run. To get exact limits:

| Where Marmot runs | What to do |
| --- | --- |
| Docker | Start the container with `--security-opt writable-cgroups=true`, on a host with cgroup v2. Marmot must be the container's first process, as it is in its image. Rootless Docker and user namespace remapping refuse this option |
| systemd | Add `Delegate=yes` to the `[Service]` section of Marmot's unit |
| Kubernetes | Kubernetes mounts a container's cgroups read-only, so limits stay best-effort. Set `resources.limits` on the pod, so the kernel holds Marmot and its plugins to that total |

## macOS and Windows

On macOS, Marmot confines plugins with the system's own sandbox (Seatbelt), for both the server and the CLI, and `marmot ingest` runs community plugins with no extra setup. macOS has no cgroups, so Marmot counts a plugin's processes itself and holds its memory with a soft limit.

Windows has no sandbox Marmot can use. Run the pipeline in Marmot's Docker image, which has the Linux sandbox:

```bash
docker run --rm -v "$PWD:/work" -w /work \
  ghcr.io/marmotdata/marmot:latest ingest -c warehouse.yaml
```

## Settings

Every setting is optional apart from `plugins.community.enabled`. Each can also be set as an environment variable, such as `MARMOT_PLUGINS_COMMUNITY_ALLOW_PRIVATE_HOSTS` for `plugins.community.allow_private_hosts`. A limit left at `0` or empty keeps its default.

`marmot ingest` reads the same settings when it runs a community plugin on its own machine, from the `plugins.community` section of the CLI's config file (`~/.config/marmot/config.yaml` on Linux) or from the same environment variables. It applies `sandbox.minimum`, `sigstore.trusted_root`, `allow_private_hosts`, `allowed_ports`, `egress_proxy` and `limits.*`; the rest apply only on the server. Unset, each takes the default in the table, so a laptop needs none of them. With `allow_private_hosts` set to `false`, `marmot ingest` refuses a private or loopback endpoint before the plugin starts, whatever `--allow-host`, `--yes` or `allow:` in the pipeline file say. To hold a Run's pod to the server's settings, set the same variables on the pod.

| Key | Description | Default |
| --- | --- | --- |
| `plugins.community.enabled` | Let administrators approve community plugins and pipelines run them | `false` |
| `plugins.community.registry_url` | Where the listing of community plugins is read from | `https://plugins.marmotdata.io` |
| `plugins.community.sandbox.minimum` | The weakest sandbox a plugin may run in: `restricted` or `namespaces` | `restricted` |
| `plugins.community.sigstore.trusted_root` | A Sigstore trusted root file to check signatures against, in place of the one built into Marmot | - |
| `plugins.community.allowlist` | A file or `https://` URL listing the only versions that may be approved, one `namespace/name@sha256:<digest>` per line | - |
| `plugins.community.allow_private_hosts` | Let a pipeline's owner allow a private, local or loopback endpoint or a Unix socket | `true` |
| `plugins.community.allowed_ports` | The only ports plugins may connect to | any |
| `plugins.community.egress_proxy` | An `http://host:port` proxy for connections to public addresses | - |
| `plugins.community.limits.memory` | Memory per plugin process, such as `512MiB` | `8GiB` |
| `plugins.community.limits.max_memory` | The most memory a pipeline may give a plugin process | none |
| `plugins.community.limits.processes` | Processes and threads per plugin | `1024` |
| `plugins.community.limits.max_processes` | The most processes a pipeline may let a plugin run | none |
| `plugins.community.limits.cpus` | CPUs per plugin, held by a cgroup | uncapped |
| `plugins.community.limits.scratch` | Size of each plugin's scratch directory | `256MiB` |
| `plugins.community.limits.run_timeout` | Seconds one run may take | `86400` |
| `plugins.community.limits.min_interval` | Fewest seconds between runs of one pipeline | `10` |
| `plugins.community.limits.max_binary_bytes` | Largest binary downloaded for one platform | `1GiB` |
| `plugins.community.limits.max_result_bytes` | Largest result of one run, in bytes | `268435456` |
| `plugins.community.limits.max_assets` | Assets one run may return | `1000000` |
| `plugins.community.limits.max_lineage` | Lineage edges one run may return | `2000000` |
| `plugins.community.limits.max_documentation` | Documentation entries one run may return | `200000` |
| `plugins.community.limits.max_statistics` | Statistics one run may return | `2000000` |
| `plugins.community.limits.max_run_history` | Run history entries one run may return | `500000` |
| `plugins.community.limits.max_glossary_terms` | Glossary terms one run may return | `100000` |
| `plugins.community.limits.max_zone_bindings` | Zone bindings one run may return | `10000` |
| `plugins.community.limits.max_string_bytes` | Bytes in one name or other short string | `4096` |
| `plugins.community.limits.max_text_bytes` | Bytes in one description or document | `1048576` |
| `plugins.community.limits.max_metadata_keys` | Metadata keys on one asset | `2000` |
| `plugins.community.limits.max_columns` | Columns in one asset's schema | `20000` |
| `plugins.community.limits.max_query_rows` | Rows one query may return | `1000000` |
| `plugins.community.limits.max_query_bytes` | Bytes one query may return | `536870912` |

## Check that it worked

The plugin shows under **Installed** on the **Community** tab with its version, and `marmot plugins info kelp-data/warehouse` prints its review. A run of its pipeline lists the assets it added.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `community plugins are not enabled on this server: an operator turns them on with plugins.community.enabled` | Set `plugins.community.enabled: true` and restart Marmot |
| `community plugins cannot be sandboxed here: this machine can only sandbox plugins at level "unavailable", below plugins.community.sandbox.minimum (restricted): this kernel has no Landlock, which the plugin sandbox needs: use Linux 5.13 or later with Landlock enabled (lsm=landlock on the kernel command line)` | Run Marmot on a kernel with Landlock enabled, or in its Docker image |
| `community plugins are not supported on this platform (windows): Marmot can only confine plugins on Linux and macOS; run the pipeline in the Marmot container instead, which has one: docker run --rm -v "$PWD:/work" -w /work ghcr.io/marmotdata/marmot:latest ingest -c <pipeline-file>` | Run the pipeline in Marmot's Docker image, as in [macOS and Windows](#macos-and-windows) |
| `/usr/bin/sandbox-exec is missing on this version of macOS, so plugins cannot be confined here; run the pipeline in the Marmot container instead, which has one: ...` | Run the pipeline in Marmot's Docker image |
| `the plugin sandbox failed its self-test on this version of macOS (<reason>); run the pipeline in the Marmot container instead, which has one: ...` | Run the pipeline in Marmot's Docker image, and report the reason |
| `Plugin limits are best-effort on this host: Marmot's cgroup also holds other processes; run Marmot in a cgroup of its own with delegation, such as a systemd unit with Delegate=yes, or as the first process of its container` | Run Marmot as a systemd unit with `Delegate=yes`, or as the container's entrypoint. See [Best-effort limits](#best-effort-limits) |
| `Plugin limits are best-effort on this host: the cgroup filesystem is read-only here, as in a container; in Docker, start Marmot's container with --security-opt writable-cgroups=true` | Start the container with `--security-opt writable-cgroups=true`, or in Kubernetes set the pod's `resources.limits`. See [Best-effort limits](#best-effort-limits) |
| `kelp-data/warehouse is not an approved community plugin on this Marmot. An administrator approves it with: marmot plugins install kelp-data/warehouse` | Ask an administrator to approve the plugin |
| `community plugin not approved: plugin kelp-data/warehouse is disabled (<reason>). An administrator can approve a version of it again in Settings, Plugins` | Read the reason in the plugin's history, then approve a version that isn't affected |
| `community plugin not approved: blocked by the plugin index: kelp-data/warehouse@0.2.0 cannot be approved or run, because <reason>` | Update to a version the index doesn't block |
| `plugin kelp-data/warehouse was stopped: it was blocked, disabled or removed on this Marmot` | The plugin was withdrawn while running. Check its history on the **Community** tab |
| `community plugin version not on the allowlist: the operator of this Marmot allows only the plugin versions listed in plugins.community.allowlist, and kelp-data/warehouse@sha256:<digest> is not one of them. Ask them to add that line` | Add `kelp-data/warehouse@sha256:<digest>` to the allowlist |
| `community plugin changed since it was reviewed: you reviewed <digest>, but kelp-data/warehouse is now <digest>. Review it again before approving` | Review the plugin again |
| `invalid request: kelp-data/warehouse 0.1.0 is not newer than the approved 0.2.0; approve it with allow_downgrade (--allow-downgrade) to go back to it` | Check that you mean to go back, then run `marmot plugins update kelp-data/warehouse --allow-downgrade`, or approve it from its review on the **Community** tab |
| `community plugin already approved: kelp-data/warehouse is already approved at version 0.1.0; update it instead` | Run `marmot plugins update kelp-data/warehouse` |
| `an image is approved together with the GitHub repository that signs it: add --identity github.com/<owner>/<repo>` | Add `--identity` with the repository that releases the plugin |
| `the signature of <image>@<digest> does not verify: <reason>` | The image wasn't signed by that repository's release workflow from its tag. Don't approve it, and tell the publisher |
| `kelp-data/warehouse is approved from the GitHub repository with ID <id> (owner <id>), but this image is signed by repository <id> (owner <id>). A repository that was deleted and recreated, or moved to another owner, is a different publisher: remove the plugin and approve it again` | Check that the repository is the same publisher before removing and approving the plugin again |
| `Pipeline kelp-warehouse needs approval to connect to localhost:5432: allow it when saving the pipeline, with "--allow-host localhost:5432" on marmot ingest, or with "allow: {hosts: ["localhost:5432"]}" in the pipeline file` | Allow the endpoint, as in [Allow local hosts and files](#allow-local-hosts-and-files) |
| `Pipeline kelp-warehouse needs approval to read /data/kelp.duckdb: allow it when saving the pipeline, with "--allow-path /data/kelp.duckdb" on marmot ingest, or with "allow: {paths: ["/data/kelp.duckdb"]}" in the pipeline file` | Allow the path. "change" in place of "read" means the plugin also writes there |
| `invalid request: the operator of this Marmot lets no community plugin reach private, local or loopback endpoints (plugins.community.allow_private_hosts), so there is nothing to allow` | Point the pipeline at a public endpoint, or ask the operator to set `plugins.community.allow_private_hosts: true` |
| `refused to connect to db.internal:5432: it resolves to 192.0.2.10, on a private or local network, and the operator of this Marmot lets no plugin reach those (plugins.community.allow_private_hosts)` | The same |
| `this plugin is not allowed to connect to api.kelp-data.com:443. Its author allows it by adding "- {host: api.kelp-data.com, port: 443}" under permissions.network in marmot-plugin.yaml; if the address comes from the pipeline's settings, check the setting the plugin's from_config rule reads` | Check the pipeline's settings. If they're right, the plugin needs a new version from its author |
| `pipeline kelp-warehouse points community plugin kelp-data/warehouse at localhost:5432, a private, local or loopback endpoint, and plugins.community.allow_private_hosts is false on this machine, so no community plugin may reach one whatever --allow-host, --yes or allow: in the pipeline file say` | `marmot ingest` runs with `allow_private_hosts` off. Point the pipeline at a public endpoint, or ask whoever runs it to allow private hosts |
| `refused to connect to api.kelp-data.com:8443: the operator of this Marmot lets plugins connect only to ports 443 (plugins.community.allowed_ports)` | Use an allowed port, or ask the operator to add it |
| `refused to connect to <host:port>: it resolves to 169.254.169.254, a link-local, metadata or otherwise unroutable address that no plugin may reach. A plugin gets credentials from its own settings, never from the machine's metadata service` | Give the pipeline credentials in its settings, or a [sign-in](../Develop/add-sign-in.md) |
| `refused to connect to <host:port>: it is one of Marmot's own endpoints (its API, database or search backend), which no plugin may reach` | Point the pipeline at another host |
| `the path setting names /home/kelp/.marmot/config.yaml, which is, holds or is inside /home/kelp/.marmot. That directory belongs to Marmot or to this machine and is never open to a plugin; point the setting at the data itself` | Point the setting at the data file |
| `the path setting names /data/kelp.duckdb, which the plugin's permissions let it change, but it is on a read-only filesystem. Mount it read-write, such as with readOnly: false on the persistentVolumeClaim of a Kubernetes Run, or point the setting at a path the plugin can write to` | Set `readOnly: false` on the Run's claim, or mount the file read-write where Marmot runs |
| `operation not permitted` when a plugin extracts an archive, copies a file with its mode and times, or sets a file's attributes or flags | At the `restricted` sandbox level the plugin shares Marmot's filesystem, so it can't change the mode, owner, times, extended attributes or flags of any file, its own included. Ask the plugin's author to skip copying file metadata, or run Marmot where the sandbox can use the `namespaces` level: on Linux with unprivileged user namespaces, outside a container whose seccomp profile forbids them |
| `the path setting holds the relative path "kelp.duckdb"; a plugin that runs sandboxed needs the full path, such as /data/kelp.duckdb` | Use the absolute path |
| `the plugin cannot open /data/kelp.duckdb (permission denied). Marmot runs as root, so the plugin runs as the user nobody (65534): make the path reachable by that user, or run Marmot as an unprivileged user` | Run Marmot as an unprivileged user, or let `nobody` read the path |
| `plugin kelp-data/warehouse was built with a plugin SDK that cannot run sandboxed; its author needs to rebuild it with a current github.com/marmotdata/plugin-sdk` | Ask the author for a release built with a current SDK |
| `over a community plugin limit: plugin kelp-data/warehouse: the plugin was stopped because it needed more than the 8GiB of memory it may use (held by the cgroup). If it really needs more, raise plugins.community.limits.memory (now 8GiB)` | Raise the setting it names. Processes and the scratch directory read the same way |
| `over a community plugin limit: plugin kelp-data/warehouse ran for longer than the 24h0m0s one run may take and was stopped. If the source really needs longer, an administrator can raise plugins.community.limits.run_timeout (now 24h0m0s)` | Raise `plugins.community.limits.run_timeout` |
| `over a community plugin limit: plugin kelp-data/warehouse returned a count of assets of 1000001, more than the 1000000 one run may return, so the run was refused as a whole and nothing was written. If the source really is that large, raise plugins.community.limits.max_assets (now 1000000)` | Narrow the pipeline with a filter, or raise the setting it names |
| `over a community plugin limit: pipeline kelp-warehouse of plugin kelp-data/warehouse last ran 4s ago and a community plugin's pipeline may start at most once every 10s; it can start again in 6s, or an administrator can lower plugins.community.limits.min_interval (now 10s)` | Wait, or lower `plugins.community.limits.min_interval` |
| `plugin kelp-data/warehouse returned documentation, which it was not approved for: the run was refused as a whole. Its author declares the documentation capability in marmot-plugin.yaml, and an administrator approves the new version` | Ask the author for a release that declares it, then approve the update |
| `the plugin binary is not the one that was approved: <path> changed on disk after Marmot checked it against the plugin's signed image` | Delete the file. Marmot downloads it again before the next run |
| `SandboxReady` is `False` with reason `SandboxSelfTestFailed` on a Run | The node can't run the sandbox. Read the pod's log, and schedule Runs on nodes whose kernel has Landlock |

## Next steps

- [Community plugins](../Plugins/community-plugins.md): how the sandbox and approvals work.
- [Kubernetes operator](../Populating/Operator.md#community-plugins): every field of a Run.
- [Create a community plugin](../Develop/create-community-plugin.md): publish your own.
