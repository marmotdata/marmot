---
title: Create a community plugin
description: Create a Marmot plugin from the template with marmot plugins new, test it in the sandbox with marmot plugins dev, release it by tag and see it listed in the plugin registry.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Create a community plugin

Build a plugin that catalogs the tables of Kelp's warehouse API and test it in the sandbox Marmot runs it in. Then release it from GitHub and see it listed in the [plugin registry](https://plugins.marmotdata.io), ready for anyone to install. The plugin lives in your own repository, and the template's release workflow builds, signs and checks every version. Once installed, it runs as a [community plugin](../Plugins/community-plugins.md): Marmot opens every connection for it, out to the hosts its manifest declares.

## Core or community?

A plugin is either a core plugin in the Marmot repository or a community plugin in a repository of your own.

| | Core plugin | Community plugin |
|---|---|---|
| Where | A pull request adding `plugins/<name>` to the [Marmot repository](https://github.com/marmotdata/marmot) | Your own repository, made from the template |
| Suits | A widely used system that many Marmot users need and the maintainers agree to own and support | Niche, internal or company-specific systems, vendors who want their own release schedule, experiments, and licences or dependencies core wouldn't ship |
| Review | Maintainer review; open an issue first to agree it belongs in core | None from the Marmot project: you release it |
| Runs | Unsandboxed, shipped with every release | In the sandbox, installed by an administrator |

A core plugin follows the repository's add-plugin requirements: an MIT licence, a README and an end-to-end test fixture.

If you're unsure, start with a community plugin. If installs show demand and you want to contribute it, it can move into core through a normal pull request. A core plugin's ID has no owner prefix, so pipelines that used `kelp-data/warehouse` switch to `warehouse`.

## Before you start

- You have Go 1.26 or later and the `marmot` CLI, 0.16.0 or later.
- You have a GitHub account and the [`gh` CLI](https://cli.github.com), signed in.
- You work on Linux or macOS, or on Windows with Docker.

<Steps>
  <Step title="Create the plugin from the template">

`marmot plugins new` copies the latest release of the [plugin template](https://github.com/marmotdata/marmot-plugin-template), which holds a working plugin, its tests and its release workflow. It names the plugin, sets the Go module path, the manifest and the licence, and makes the first commit. In the commands on this page, replace `<owner>` with your GitHub account or organization and `<name>` with your plugin's name, in lower case:

```bash
marmot plugins new <owner>/<name>
cd marmot-plugin-<name>
```

Publish it as a public GitHub repository named `marmot-plugin-<name>`. The registry lists repositories with the `marmot-plugin` topic, so add it now:

```bash
gh repo create <owner>/marmot-plugin-<name> --public --source . --push
gh repo edit <owner>/marmot-plugin-<name> --add-topic marmot-plugin
```

On another git host, such as GitLab or Gitea, pass the module path with `--module`, such as `marmot plugins new <name> --module gitlab.com/<owner>/marmot-plugin-<name>`, and push the folder as usual. `marmot plugins dev` runs the plugin from any host. The registry lists GitHub repositories only, and `marmot plugins install` takes images signed by a GitHub release workflow, so elsewhere run your build as a [local plugin](plugin-sdk-reference.md#run-a-local-build).

You can also select **Use this template** on the template's GitHub page; its **Set up the plugin** workflow then renames the plugin on the first push.

  </Step>
  <Step title="Write Discover">

`source.go` holds the plugin's settings in `Config` and its discovery in `Discover`. Make every connection with `pluginsdk.HTTPClient(ctx)`, or `pluginsdk.Dialer(ctx)` for other protocols, because the plugin has no network of its own in the sandbox:

```go
func (s *Source) Discover(ctx context.Context, _ pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
    req, err := http.NewRequestWithContext(ctx, http.MethodGet,
        s.config.URL+"/v1/tables", nil)
    if err != nil {
        return nil, err
    }
    resp, err := pluginsdk.HTTPClient(ctx).Do(req)
    if err != nil {
        return nil, fmt.Errorf("listing tables: %w", err)
    }
    defer resp.Body.Close()

    var tables []struct{ Schema, Name string }
    if err := json.NewDecoder(resp.Body).Decode(&tables); err != nil {
        return nil, err
    }
    result := &pluginsdk.DiscoveryResult{}
    for _, t := range tables {
        name := t.Name
        mrn := s.config.AssetMRN("Table", "Warehouse", t.Schema, t.Name)
        result.Assets = append(result.Assets, pluginsdk.Asset{
            Name: &name, MRN: &mrn, Type: "Table",
            Providers: []string{"Warehouse"},
        })
    }
    return result, nil
}
```

`marmot-plugin.yaml` declares every host the plugin connects to. The template already lets it reach the host in its `url` setting, so leave the manifest alone unless the next step reports a blocked connection.

The [plugin SDK reference](plugin-sdk-reference.md) covers settings, MRNs and schemas, and the [plugin manifest reference](plugin-manifest-reference.md) every permission.

  </Step>
  <Step title="Test it in the sandbox">

`marmot plugins dev` builds the plugin and runs it in the same sandbox Marmot runs community plugins in, with exactly the permissions in `marmot-plugin.yaml`. Give it a pipeline file, in the format `marmot ingest` takes:

```yaml
name: <name>-dev
runs:
  - <name>:
      url: https://api.kelp-data.com
```

Print what `Discover` returns, without sending anything to Marmot:

```bash
marmot plugins dev -c pipeline.yaml --dry-run
```

It keeps watching the plugin's Go files, `go.mod`, `marmot-plugin.yaml` and the pipeline file, and builds and runs again on every change until you stop it with Ctrl-C. Add `--once` to run once and exit.

A connection the manifest doesn't allow is refused, and the output names the line to add:

```text
Blocked: connection to auth.kelp-data.com:443
  Add under permissions.network in marmot-plugin.yaml:
    - {host: auth.kelp-data.com, port: 443}
```

A file the plugin isn't allowed to open is reported the same way, with the line to add under `permissions.files`. Without `--dry-run`, the plugin's assets go to the Marmot the CLI is signed in to, as pipeline `<name>-dev`; your account needs `ingestion:manage`. The plugin needn't be installed there.

On Windows, `marmot plugins dev` builds the plugin for Linux and runs it in Marmot's Docker image, as `--docker` does on any system. In the container, `localhost` is the container: reach your own machine as `host.docker.internal`.

  </Step>
  <Step title="Release it by tag">

Commit your changes and push a version tag:

```bash
git tag v0.1.0
git push origin main v0.1.0
```

The release workflow builds the plugin for Linux and macOS, pushes it to GitHub Container Registry, signs it and checks it the way the registry does. A failed check names a code and the fix; see [check codes](plugin-manifest-reference.md#check-codes).

The first time, make the package public: open it from the repository's **Packages** list, select **Package settings**, then **Change visibility**. Marmot downloads it without signing in.

  </Step>
  <Step title="See it listed">

The registry looks for new releases every hour, checks each one and lists it. A release whose image it can't pull yet stays pending for 5 checks before it fails. The registry waits longer between those checks each time, starting at an hour. Read its result for your plugin:

```bash
marmot plugins status <owner>/<name>
```

It shows each release with its state and every problem with its fix. Once listed, the plugin has a page in the registry with its permissions and the command to install it:

<ThemedImg
  lightSrc="/img/community-registry-listing-light.png"
  darkSrc="/img/community-registry-listing-dark.png"
  alt="The plugin registry listing the Warehouse plugin by kelp-data as a community plugin"
  size="window"
/>

  </Step>
  <Step title="Install it">

On a Marmot with community plugins turned on, an administrator reviews and approves it:

```bash
marmot plugins install <owner>/<name>
```

Pipelines then use it as source `<owner>/<name>`. See [Install community plugins](../Configure/install-community-plugins.md).

  </Step>
</Steps>

## Next steps

- [Plugin manifest reference](plugin-manifest-reference.md): every permission, and what each check code means.
- [Add a sign-in to your plugin](add-sign-in.md): OAuth, GitHub, Marmot's identity and AWS roles.
- [Plugin SDK reference](plugin-sdk-reference.md): settings, MRNs, schemas and tests.
