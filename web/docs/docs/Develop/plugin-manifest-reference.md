---
title: Plugin manifest reference
description: Every key of marmot-plugin.yaml, what each permission lets a community plugin do and every release check code with its fix.
---

# Plugin manifest reference

`marmot-plugin.yaml` names a plugin and declares everything it may do. The plugin embeds the file and passes it to `pluginsdk.Serve`, and the release action copies it into the signed image. Marmot shows it to the administrator who [installs the plugin](../Configure/install-community-plugins.md) and holds the plugin to it in the [sandbox](../Plugins/community-plugins.md). [Create a community plugin](create-community-plugin.md) walks through writing one.

```yaml
schema_version: 1
name: warehouse
display_name: Warehouse
description: Catalogs the databases, schemas and tables of the Kelp warehouse
category: warehouse
icon: warehouse
marmot_version: ">=0.16.0"
permissions:
  network:
    - host: api.kelp-data.com
      port: 443
    - from_config: host
      port_from_config: port
      default_port: 5432
  files:
    - from_config: path
      access: read
  capabilities: [documentation, statistics]
```

## Top-level keys

| Key | Required | Value |
| --- | --- | --- |
| `schema_version` | Yes | `1` |
| `name` | Yes | 2 to 39 lower-case letters, digits and hyphens, starting with a letter or digit. The plugin's ID is `<github-owner>/<name>`, and the owner comes from the repository, never from this file |
| `display_name` | No | The name shown in the registry and in Marmot |
| `description` | No | One line on what the plugin catalogs |
| `category` | No | The registry's category, such as `warehouse`, `database` or `other` |
| `icon` | No | An icon name for the pipeline form. The registry shows every community plugin with the same neutral icon |
| `marmot_version` | No | The Marmot releases the plugin works with, as a semver constraint such as `">=0.16.0"` |
| `permissions` | Yes | What the plugin may do, in the sections that follow. A plugin that only returns assets and lineage from public hosts declares only `network` |

Marmot parses the file strictly: an unknown or repeated key is an error. The binary reports the same name and permissions as the file, or `pluginsdk.Serve` stops with an error naming the difference.

## Network

Each entry under `permissions.network` lets the plugin open TCP connections to one endpoint. Marmot opens every connection for the plugin and refuses anything no rule covers. A manifest holds at most 64 rules.

| Key | Value |
| --- | --- |
| `host` | One DNS name, with an optional leading `*.` label that matches every name under it but never the name itself. Needs `port` |
| `port` | The TCP port of a `host` rule, a fixed port for a `from_config` rule, or the only port of an `any_public_host` rule |
| `from_config` | The config setting that holds the host: a name or address, `host:port`, a URL, or several of those as a list or separated by commas. Name a nested setting by its path, such as `connection.host` |
| `port_from_config` | The config setting that holds the port of a `from_config` rule |
| `default_port` | The port of a `from_config` rule when neither `port`, `port_from_config` nor the host setting names one, and the host setting isn't an `http`, `https`, `ws` or `wss` URL |
| `any_public_host` | `true` lets the plugin connect to any host on the public internet, on `port` or on any port when the rule has none, and to a private host the pipeline's owner allows. It takes no other key |

A `from_config` rule takes its port from `port`, then the `port_from_config` setting, then the port written in the host setting, then the usual port of a URL's scheme, then `default_port`. The schemes with a usual port are `http` and `ws` on 80 and `https` and `wss` on 443, so `http://wiki.example.com` uses 80 and `http://wiki.example.com:3000` uses 3000. A URL with another scheme and no port uses `default_port`. The setting of a `from_config` rule can also hold a Unix socket, written as `unix:` and an absolute path, or as the directory the socket is in.

A rule may not name a bare `*`, a wildcard at or directly under a public suffix such as `*.co.uk` or `*.github.io`, an IP address in any spelling, a range or a URL. Public suffixes include hosting services that give each customer a name, such as `herokuapp.com` and `workers.dev`. A host the user chooses comes through `from_config`.

Use `any_public_host` for a plugin that reaches hosts you can't list, such as any website or any vendor's API. When you know the hosts, name them with `host` rules instead: the administrator sees exactly where the plugin connects, and a narrower rule is easier to approve. Under an `any_public_host` rule, a private, local or loopback address needs the pipeline's owner to allow it, as for any other rule. A sign-in endpoint or a `workload_identity` sign-in needs a rule that names its host.

The same rules decide the plugin's DNS questions through `LookupHost`, `LookupSRV` and `LookupTXT`: Marmot answers only for names a rule covers. With `any_public_host` it answers for any name, with its private addresses only when the pipeline allows the host.

| Rule | What the administrator sees |
| --- | --- |
| `{host: api.kelp-data.com, port: 443}` | Connects to api.kelp-data.com, port 443 |
| `{host: "*.kelp-data.com", port: 443}` | Connects to any host under kelp-data.com, port 443 |
| `{from_config: host, default_port: 5432}` | Connects to the host you set in each pipeline, on the port the host names or the usual port of an http, https, ws or wss address, otherwise port 5432 |
| `{from_config: url, port_from_config: port}` | Connects to the host and port you set in each pipeline |
| `{any_public_host: true, port: 443}` | Can connect to any host on the public internet, port 443 |
| `{any_public_host: true}` | Can connect to any host on the public internet |

A private, local or loopback address, or a Unix socket, also needs the pipeline's owner to [allow it for the pipeline](../Configure/install-community-plugins.md#allow-local-hosts-and-files). A link-local or cloud metadata address and Marmot's own API, database and search backend are refused whatever the rules say.

## Files

Each entry under `permissions.files` lets the plugin open the local file or directory one config setting holds, for engines such as DuckDB or SQLite. The manifest names the setting and never a path: the path is the pipeline's, and its owner confirms it before Marmot grants it. A manifest holds at most 16 file rules.

| Key | Value |
| --- | --- |
| `from_config` | The config setting that holds the path, such as `path` or `database.path` |
| `access` | `read`, the default, or `read_write` for an engine that writes beside the file it opens, such as a journal or a write-ahead log |

The path must be absolute. Marmot resolves symbolic links first and never grants Marmot's own configuration, data or plugin directories, the machine's secrets or the whole filesystem. Temporary files go in the plugin's own scratch directory, which needs no rule.

## Capabilities

Assets and lineage need no declaration. Everything else a plugin returns or offers is a capability under `permissions.capabilities`. `pluginsdk.Serve` refuses to start a plugin that does more or less than it declares, and Marmot refuses an undeclared section of a result as a whole.

| Capability | The plugin | What the administrator sees |
| --- | --- | --- |
| `documentation` | Returns documentation from `Discover` | Adds documentation to the assets it discovers |
| `statistics` | Returns statistics from `Discover` | Adds statistics to the assets it discovers |
| `run_history` | Returns run history from `Discover` | Adds run history to the assets it discovers |
| `glossary` | Returns glossary terms from `Discover` | Creates glossary terms |
| `zone_bindings` | Returns zone bindings from `Discover` | Tells Marmot which zone the hosts it connects to belong to |
| `data_preview` | Implements `DataFetcher` | Can show sample rows from the systems you connect it to |
| `query` | Implements `Querier` | Can run queries against the systems you connect it to |
| `tools` | Implements `Toolset` | Adds tools that AI agents can call |
| `triggers` | Implements `Watcher` | Can start runs of its pipelines when something changes in the systems it watches |
| `workload_identity` | Signs in with Marmot's identity | Signs in to the hosts it connects to as the Marmot pipeline that runs it |

Marmot keeps documentation, statistics and run history to the assets the plugin itself discovered, and zone bindings to the hosts it connected to in that run. It doesn't ask a community plugin for a data preview.

## Sign-in

Each entry under `permissions.sign_in` asks Marmot to run a sign-in for the plugin, so the plugin holds a short-lived token and never the secret behind it. A manifest holds at most 8 sign-ins, one of each type except `oauth2`, and no two may write the same setting. [Add a sign-in to your plugin](add-sign-in.md) shows each in use.

| Type | Marmot |
| --- | --- |
| `oauth2` | Runs an OAuth authorisation code flow with PKCE against `authorize_url` and `token_url`, asking for `scopes`, and writes a fresh access token into the setting named by `token_field` before each call. It keeps the client secret and the refresh token |
| `github` | Writes a short-lived GitHub token for the repositories chosen for the pipeline into the `token` setting before each call |
| `aws` | Lets the AWS credential helper reach the Security Token Service endpoints (`sts.*.amazonaws.com`) on port 443 without a network rule for each region |
| `gcp` | Lets the Google Cloud credential helper reach `sts.googleapis.com`, `iamcredentials.googleapis.com` and `oauth2.googleapis.com` on port 443 without network rules of their own |
| `azure` | Lets the Entra ID credential helper reach `login.microsoftonline.com`, `login.microsoftonline.us` and `login.chinacloudapi.cn` on port 443 without network rules of their own |

The keys of an `oauth2` sign-in:

| Key | Value |
| --- | --- |
| `authorize_url` | The provider's authorisation endpoint. `https`, without a user name or fragment, at a host a `host` rule names |
| `token_url` | The provider's token endpoint, under the same conditions |
| `scopes` | The OAuth scopes asked for, at most 32 |
| `token_field` | The config setting Marmot writes the access token into, such as `access_token` |

A `github`, `aws`, `gcp` or `azure` sign-in takes no other keys. A `github` sign-in also needs a rule that reaches `api.github.com:443`.

## Resources

`permissions.resources` says what the plugin expects to need at its peak, for plugins that need more than most. It asks and never grants: an operator's ceiling still applies.

| Key | Value |
| --- | --- |
| `memory` | A whole number of `MiB` or `GiB`, from `16MiB` to `1024GiB` |
| `processes` | The most processes and threads the plugin runs at once, up to 65536 |

This version of Marmot shows the declaration as a warning on the review. It runs the plugin under the operator's limits: 8 GiB of memory and 1024 processes, unless [`plugins.community.limits`](../Configure/index.md#community-plugins) says otherwise. A change to `resources` never needs a new approval.

## What makes an update need approval

An administrator approves exactly the permissions they reviewed. A new version installs in one step when it asks for nothing more, and needs a new review when it adds any of these:

- a network rule, a wider wildcard or another port
- a file rule, or `read` turned into `read_write`
- a capability
- a sign-in, or one with other endpoints or another scope
- a change to the tools or triggers it offers

## Check codes

The release action, `marmot plugins check-release` and the plugin registry check every release the same way, without running it. Each failure has a stable code, what failed and the fix. `marmot plugins status <owner>/<name>` shows the registry's result for each release.

### Manifest

| Code | Means | Fix |
| --- | --- | --- |
| `image-unavailable` | The image or its signatures can't be read, or the registry still couldn't pull the release after 5 checks, which it spaces further apart each time | Push the release with the plugin release action and make the package public. The registry checks again when you tag a new version |
| `image-invalid` | The reference isn't an OCI image index, or the index is far larger or not valid JSON | Release with the plugin release action |
| `version-missing` | The image index has no version annotation | Release with the plugin release action, which sets it from the tag |
| `version-invalid` | The version isn't of the form `1.2.0` | Tag releases `v<major>.<minor>.<patch>`, such as `v0.1.0` |
| `version-tag` | The tag holds an image that says it is another version | Push each release under its own tag, `v<version>`, and never move a tag |
| `version-moved` | A listed tag now holds another digest | Never move a release tag; release a new version instead |
| `manifest-missing` | The image carries no `marmot-plugin.yaml`, or the repository has none at the tag | Add `marmot-plugin.yaml` beside `main.go` and release with the plugin release action |
| `manifest-invalid` | The `marmot-plugin.yaml` in the image doesn't parse | Fix `marmot-plugin.yaml` and release a new version |
| `manifest-name` | `name` can't be a plugin name, or a release renames a listed plugin | Use 2 to 39 lower-case letters, digits and hyphens. Keep the listed name; a new name is a new plugin in a repository of its own |
| `manifest-differs` | The image's `marmot-plugin.yaml` isn't the repository's at the release | Release from the tagged commit with the plugin release action |
| `name-taken` | Another repository already publishes a plugin with this owner and name. The registry reports it for the plugin as a whole | Give this plugin another `name` in `marmot-plugin.yaml` |

### Signature

| Code | Means | Fix |
| --- | --- | --- |
| `signature-missing` | No Sigstore signature is stored beside the image | Sign the image index keyless with cosign v3 in the release workflow; the plugin release action does |
| `signature-format` | The bundle can't be read, is older than cosign v3 writes or is an attestation | Sign with cosign v3, which the plugin release action pins |
| `signature-identity` | It wasn't signed by a GitHub Actions workflow of this repository building the tag `v<version>`, or by the workflow earlier releases used | Release from the repository's release workflow, from the tag, with the same workflow file each time |
| `signature-repository-id` | The repository or its owner has another numeric GitHub ID than when it was first listed | A repository that was recreated or moved to another owner is a different publisher: release from the original |
| `signature-invalid` | The signature doesn't verify | Sign the image index again with cosign v3 from the release workflow |

### Permissions

| Code | Means | Fix |
| --- | --- | --- |
| `artifact-layout` | The index doesn't hold one gzipped binary per named platform | Release with the plugin release action |
| `artifact-too-large` | A binary is over the size limit, 1 GiB by default, compressed or as built | Build with `-trimpath -ldflags="-s -w"` and drop unused dependencies |
| `permissions-mismatch` | A binary doesn't embed the `marmot-plugin.yaml` the image carries | Embed the file with `go:embed`, pass it to `pluginsdk.Serve` as `Manifest` and build from the same file |

### Warnings

Warnings never fail a release. The registry and Marmot show them to anyone installing the plugin.

| Code | Means | Fix |
| --- | --- | --- |
| `name-lookalike` | The name is one letter away from a built-in plugin | Choose a name people won't mistake for it |
| `name-reserved` | The name or display name contains "official", "verified" or "Marmot" | Remove the word from `name` and `display_name` |
| `platform-missing` | There is no binary for one of `linux/amd64`, `linux/arm64`, `darwin/amd64` or `darwin/arm64` | Build for every platform; the plugin release action does |
| `resources-unshown` | The manifest declares `resources`, which this version of Marmot can't show | Nothing to do; Marmot runs the plugin under the operator's limits |

## Next steps

- [Create a community plugin](create-community-plugin.md): write, test and release a plugin from the template.
- [Plugin SDK reference](plugin-sdk-reference.md): the config spec, MRNs, the network helpers and tests.
- [Add a sign-in to your plugin](add-sign-in.md): OAuth, GitHub, Marmot's identity and AWS roles.
