---
title: Plugin SDK reference
description: The plugin SDK's interfaces, config spec, MRNs, column schema, network helpers, sign-in and tests, and how Marmot loads and installs a plugin binary.
---

# Plugin SDK reference

The [plugin SDK](https://github.com/marmotdata/plugin-sdk) is the Go module every Marmot plugin is built on. A plugin is a standalone binary that Marmot starts on demand and talks to over gRPC: once to read its metadata, then once per call to validate a configuration and discover assets. [Create a community plugin](create-community-plugin.md) builds one from the template, and the [plugin manifest reference](plugin-manifest-reference.md) lists what a plugin may declare in `marmot-plugin.yaml`.

## Source interface

All plugins implement the `pluginsdk.Source` interface:

```go
type Source interface {
    Validate(config RawConfig) (RawConfig, error)
    Discover(ctx context.Context, config RawConfig) (*DiscoveryResult, error)
}
```

**Validate**: Unmarshals and validates configuration before discovery runs
**Discover**: Performs the actual asset discovery and returns assets, lineage and documentation

Marmot spawns a fresh plugin process for every call, so `Validate` and `Discover` never share an instance across calls. The SDK runs `Validate` before `Discover` in each process, which means state your `Validate` sets on the `Source` (the parsed config, computed limits) is always there when `Discover` runs.

A `Source` can also implement `Querier`, which lets Marmot run read-only data queries against the source:

```go
type Querier interface {
    PlanQuery(ctx context.Context, config RawConfig, req QueryRequest) (*QueryPlan, error)
    ExecuteQuery(ctx context.Context, config RawConfig, req QueryRequest, emit func(chunk QueryResultChunk) error) error
}
```

`PlanQuery` reports which assets a statement would read, as MRNs, without running it. Marmot checks those against what the caller may query before it calls `ExecuteQuery`, so `PlanQuery` must have no side effects and should refuse anything that isn't a read. `ExecuteQuery` runs the statement and sends the rows back in chunks through `emit`, with the column names in the first one. `Serve` detects the interface, so there's nothing to register.

## Serve the plugin

`main.go` embeds `marmot-plugin.yaml` and hands the source to `pluginsdk.Serve`, which blocks until Marmot disconnects:

```go
package main

import (
    _ "embed"

    pluginsdk "github.com/marmotdata/plugin-sdk"
)

//go:embed marmot-plugin.yaml
var manifest []byte

func main() {
    pluginsdk.Serve(&pluginsdk.ServeConfig{
        Meta: pluginsdk.Meta{
            ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
        },
        Source:   &Source{},
        Manifest: manifest,
    })
}
```

`Serve` fills `Meta.ID`, `Name`, `Description`, `Category`, `Icon` and `MarmotVersion` from the manifest, so leave them out of `Meta`. A `Meta` value that differs from the manifest stops the plugin with an error, and so does a `Source` that implements an interface the manifest doesn't declare as a capability.

`MarmotVersion` is the lowest Marmot release the plugin works with, as a semver constraint such as `">=0.16.0"`. Raise it when the plugin starts relying on something only a newer release provides. Marmot refuses to load a plugin that excludes it. Plugins in the Marmot repository set it in `Meta`, and CI fails without it. See [plugin updates](../Configure/plugin-updates.md).

## Configuration spec generation

The `pluginsdk.GenerateConfigSpec()` function automatically generates a UI-ready configuration schema from your Config struct using struct tags:

```go
type Config struct {
    pluginsdk.BaseConfig `json:",inline"`

    // Text input
    Greeting string `json:"greeting" description:"Custom greeting message"`

    // Dropdown/select (using oneof validation)
    Mode string `json:"mode" description:"Operation mode" validate:"oneof=simple advanced"`

    // Sensitive field (password input)
    APIKey string `json:"api_key" description:"API authentication key" sensitive:"true"`

    // Number input with validation
    Timeout int `json:"timeout" description:"Request timeout in seconds" validate:"min=1,max=300" default:"30"`

    // Required field
    Host string `json:"host" description:"Server hostname" validate:"required"`

    // Nested object
    TLS *TLSConfig `json:"tls,omitempty" description:"TLS configuration"`
}
```

Supported tags:

- `json`: Field name in JSON
- `description`: Help text shown in UI
- `label`: Display label (defaults to a title-cased field name)
- `validate`: Validation rules (required, min, max, oneof, etc.)
- `sensitive`: Marks field as password/secret
- `default`: Default value

The `default` tag pre-fills the UI form, but configs written manually (a CLI ingest file, for example) skip the form. Call `pluginsdk.ApplyDefaults(config, rawConfig)` in `Validate` so the defaults apply either way: it sets every field with a `default` tag whose key is absent from the raw config. Tag values are parsed as JSON (`default:"true"`, `default:"30"`, `default:"[\"a\",\"b\"]"`); values that are not valid JSON apply verbatim to string fields (`default:"production"`).

`BaseConfig` adds the standard `tags`, `external_links`, `filter` and `zone` fields every plugin supports. Filtering is applied by Marmot after discovery; your plugin only needs to carry the config. `zone` goes into your assets' MRNs through `AssetMRN`; see [Name assets with MRNs](#name-assets-with-mrns).

## Network access

Marmot runs a community plugin without network access of its own and opens each connection for it, after checking the connection against the plugin's [network rules](plugin-manifest-reference.md#network). Make every connection with the SDK's helpers, and the same binary works sandboxed and unsandboxed:

| Helper | Use it for |
| --- | --- |
| `Dialer(ctx)` | A dial function with the signature of `net.Dialer.DialContext`, for drivers that take one, such as `pgx`. It also dials a Unix socket |
| `HTTPClient(ctx)`, `HTTPTransport(ctx)` | Every HTTP request, and the HTTP client option of the SDKs the plugin uses |
| `GRPCDialOptions(ctx)` | Options to add to `grpc.NewClient` |
| `LookupHost`, `LookupSRV`, `LookupTXT` | DNS questions a driver needs answered before it connects, with the signatures of `net.Resolver` |

Hand each helper to the client it serves:

```go
pool.ConnConfig.DialFunc = pluginsdk.Dialer(ctx)

client := pluginsdk.HTTPClient(ctx)

conn, err := grpc.NewClient(target,
    append(pluginsdk.GRPCDialOptions(ctx), grpc.WithTransportCredentials(creds))...)
```

The plugin sends the host name as it wrote it, and Marmot resolves it and connects. TLS still runs inside the plugin, so Marmot sees only encrypted bytes. A connection made any other way, such as with `http.DefaultClient` or a driver's default dialer, fails in the sandbox. A refused connection fails with Marmot's reason as its error, and the reason names the line to add to the manifest.

Connecting to a name needs no lookup. Some drivers look records up themselves, such as the SRV and TXT records behind a `mongodb+srv://` address. Give such a driver the lookup helpers where it takes them, or look the records up in the plugin and hand the driver the result:

```go
_, servers, err := pluginsdk.LookupSRV(ctx, "mongodb", "tcp", "cluster0.example.net")
```

Marmot answers only for names the network rules cover, and a refused lookup fails with a `*net.DNSError`.

A sandboxed plugin sees none of the machine's files or environment. The SDK builds the time zone database and a set of root certificates into every binary. We recommend building with `CGO_ENABLED=0`, so the plugin doesn't depend on the libraries of the machine it runs on. A cgo plugin still runs: the sandbox lets it read and run the system's shared libraries.

The credential helpers refuse credentials from the machine itself in the sandbox, such as a default credential chain, Application Default Credentials or a cloud metadata service, with `pluginsdk.ErrAmbientCredentials`. Credentials from the plugin's own settings, Marmot's identity and AWS roles work; see [Add a sign-in to your plugin](add-sign-in.md).

## Name assets with MRNs

Every asset needs an [MRN](../MRNs/index.md) that no other asset has. Marmot treats two writes with the same MRN as the same asset and fails a run that produces one MRN twice. The MRN therefore carries the asset's full path inside the system.

### Your own assets

Build the MRN of every asset your plugin discovers with `AssetMRN` on its config. Pass the levels of the system's own hierarchy, outermost first:

```go
mrnValue := s.config.AssetMRN("Table", "PostgreSQL", database, schema, table)
// mrn://asset/table/postgresql/analytics.public.orders
// or, with zone: prod-eu set on the pipeline,
// mrn://asset/table/postgresql@prod-eu/analytics.public.orders
```

`AssetMRN` adds the pipeline's `zone`, so two systems of the same technology never share assets. Keep `Asset.Name` as the object's own name, such as `orders`: the MRN carries the database and schema. Use the same helper for lineage edges, documentation, statistics and `ParentMRN` that point at your own assets, so the strings match exactly. The [qualified names table](../MRNs/index.md#qualified-names) lists the levels each provider uses.

`mrn.Asset` from `github.com/marmotdata/plugin-sdk/mrn` builds the same MRN without a zone, and `.WithZone` adds one:

```go
m := mrn.Asset("Table", "PostgreSQL", "analytics", "public", "orders").
    WithZone("prod-eu")
mrnValue := m.String()
```

With one level, the name is used as it is, so a Kafka topic `orders.v1` keeps its dots. With several, a level holding a dot is quoted, so `my.db` gives `"my.db".public.orders`. Parts are lowercased and normalised to Unicode NFC, `/` and whitespace become `-`, and an `@` in the provider or zone becomes `-`.

### Assets another plugin owns

A lineage target, a dbt source or a Kafka Connect sink belongs to another system's plugin. Name it the way that plugin does, with that provider's levels. When all you know is the address you were given, add it as a host hint with `.WithHost`, lowercase and with the port:

```go
target := mrn.Asset("Table", "PostgreSQL", "shop", "public", "orders").
    WithHost("pg-eu:5432").String()
```

Marmot resolves the hint to the zone bound to that host and falls back to no zone, and never stores the hint itself. Don't use a host hint for your own assets. If your config can name the zone outright, as `catalog_map` does in the Trino plugin, prefer that over the hint.

### Report the hosts you connect to

A plugin that connects to a server over the network reports the host, port and zone in `ZoneBindings`, so other plugins' host hints for that server land in its zone:

```go
result.ZoneBindings = append(result.ZoneBindings,
    pluginsdk.ZoneBinding{
        Provider: "PostgreSQL",
        Host:     "db.internal:5432",
        Zone:     s.config.Zone,
    })
```

Use the provider as it appears in your MRNs, the lowercased host and an explicit port. Cloud services and plugins that read local files leave it out.

### Keep existing assets when names change

If a new version of your plugin names an asset differently, list the MRNs earlier versions gave it in `PreviousMRNs`. Marmot moves the existing asset to the new MRN, keeping its id and everything people added to it, instead of creating a second asset and deleting the first as stale:

```go
asset.PreviousMRNs = []string{"mrn://table/postgresql/orders"}
```

Marmot already tries the older form built from the asset's type, provider and `Name`, and the same MRN without a zone, so list only names that differ from those.

### Describe how your systems are told apart

Two fields on `Meta` tell Marmot how your plugin's systems relate to others:

- **`IdentityScope`** says what makes one system different from another of the same technology. Use `pluginsdk.IdentityScopeNetwork`, which is also what an empty value means, for servers reached over the network, such as PostgreSQL or Kafka. Use `pluginsdk.IdentityScopeAccount` for cloud services whose account or project is already in every name, such as BigQuery. Use `pluginsdk.IdentityScopeFile` for a file on the machine running the plugin, such as a DuckDB database; the CLI then gives each machine its own zone unless the config sets one.
- **`Federates`** is `true` for a plugin that catalogs assets other systems own, such as Trino, OpenMetadata or dbt. When it and the system's own plugin describe the same asset, the owning plugin's description, schema and metadata win.

```go
Meta: pluginsdk.Meta{
    ID:            "warehouse",
    MarmotVersion: ">=0.13.0",
    IdentityScope: pluginsdk.IdentityScopeNetwork,
    Federates:     false,
    // ...
},
```

## Column schema

Table-shaped assets can attach a column list that Marmot renders as a tabular "Formatted" view on the asset's Schema tab, with a "Raw" JSON view alongside it. `pluginsdk.SetColumns` marshals a slice of columns into the JSON shape Marmot expects and stores it under the `columns` key of `Asset.Schema`:

```go
cols := []pluginsdk.Column{
    {Name: "id", DataType: "INTEGER", Nullable: false, PrimaryKey: true, Description: "Surrogate key"},
    {Name: "email", DataType: "VARCHAR", Nullable: true},
}
if err := pluginsdk.SetColumns(asset, cols); err != nil {
    return nil, fmt.Errorf("attaching columns: %w", err)
}
```

`Column` is a convenience, not a requirement: `SetColumns` accepts a slice of any type that marshals to the recognised shape. To add source-specific fields, embed `Column` in your own type. Embedding flattens it into the same JSON object, so the view reads the canonical fields and the extras stay in the Raw view:

```go
type clickhouseColumn struct {
    pluginsdk.Column
    Codec string `json:"codec,omitempty"`
}

cols := []clickhouseColumn{
    {Column: pluginsdk.Column{Name: "id", DataType: "UInt64", PrimaryKey: true}},
    {Column: pluginsdk.Column{Name: "created_at", DataType: "DateTime"}, Codec: "ZSTD"},
}
if err := pluginsdk.SetColumns(asset, cols); err != nil {
    return nil, fmt.Errorf("attaching columns: %w", err)
}
```

which stores under `Asset.Schema["columns"]`:

```json
[
  {
    "column_name": "id",
    "data_type": "UInt64",
    "is_nullable": false,
    "is_primary_key": true
  },
  {
    "column_name": "created_at",
    "data_type": "DateTime",
    "is_nullable": false,
    "codec": "ZSTD"
  }
]
```

`SetColumns` replaces the column list on every call, so build the whole list and set it once. To mix different column types in one call, a plain `Column` and an extended one, wrap them in a `[]any`:

```go
cols := []any{
    pluginsdk.Column{Name: "id", DataType: "UInt64", PrimaryKey: true},
    clickhouseColumn{Column: pluginsdk.Column{Name: "created_at", DataType: "DateTime"}, Codec: "ZSTD"},
}
if err := pluginsdk.SetColumns(asset, cols); err != nil {
    return nil, fmt.Errorf("attaching columns: %w", err)
}
```

Marmot detects the format when the first element has a string `column_name` and a string `data_type`. Recognised keys:

| Key | Type | Notes |
| --- | --- | --- |
| `column_name` | string | Required. The column name. |
| `data_type` | string | Rendered as the type badge. Falls back to `unknown` when absent. |
| `is_nullable` | bool or string | Drives the Required/Optional badge. Boolean `false`, or the Trino-style string `"NO"`, marks the column Required. Omit the key to show no badge. |
| `is_primary_key` | bool | `true` adds a Primary Key annotation. `primary_key` is also accepted. |
| `is_sorting_key` | bool | `true` adds a Sorting Key annotation. |
| `description` | string | Column description. `comment` is also accepted. |
| `default_expression` | any | Shown as the column default. |

Only `column_name` and `data_type` are required. Any other keys you emit are preserved in the Raw view but ignored by the Formatted view.

`Column` also carries `is_foreign_key` and `is_pii` (both `bool`, omitted when false). They are recorded ahead of column-level lineage and governance work; the Formatted view does not render them yet, so for now they show only in the Raw view.

Pick one spelling per key and stay consistent. The accepted aliases (`primary_key` for `is_primary_key`, `comment` for `description`, the string form of `is_nullable`) exist because the core plugins predate a single convention; the Formatted view reads all of them so every plugin renders correctly. New plugins should prefer the keys in the [Column schema](#column-schema) table.

## Sign in with Marmot's identity

A plugin whose system can trust an external issuer can sign in with [Marmot's identity](../workload-identity.md) instead of a password or key. List the ways to sign in in `Meta.SignIn`, and embed `pluginsdk.Federation` in the config. A method with `Identity: pluginsdk.SignInIdentityMarmot` declares in `Federation` how the system takes the token, which also decides the token's audience:

| `Kind` | The system | Audience | Read the token with |
| --- | --- | --- | --- |
| `cloud-sts` | Swaps it at AWS, Google Cloud or Azure for the cloud's credentials | The cloud's own | `AWSIdentitySignIn()`, `GCPIdentitySignIn()` or `AzureIdentitySignIn()` and the SDK's cloud configs |
| `bearer` | Takes it on each request | The origin of the URL in the `AudienceFrom` setting | `pluginsdk.IdentityBearerTransport` |
| `client-assertion` | Takes it as a client assertion at its OAuth token endpoint | The same | `pluginsdk.IdentityClientAssertion` |
| `token-exchange` | Swaps it for its own token at its OAuth token endpoint | The same | `pluginsdk.IdentityTokenExchange` |

A database a cloud manages takes a password made from the cloud's credentials: keep `AWSDatabaseIdentity`, `GCPDatabaseIdentity` and `AzureDatabaseIdentity` in `aws`, `gcp` and `azure` settings, declare `AWSDatabaseSignIn()`, `GCPDatabaseSignIn()` and `AzureDatabaseSignIn()`, and ask `pluginsdk.DatabasePassword` for each connection's password.

Marmot derives the audience from these declarations, never from the config, and the helpers send the token only to the audience's address. `Trust` lists the steps that make the system trust Marmot, with `{{issuer}}`, `{{subject}}`, `{{audience}}` and `{{config.<setting>}}` filled in on the add source form. Check the declarations in a test with `pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec)`, and use `plugintest.NewIssuer(t)` for a fake issuer whose tokens a fake system can verify:

```go
issuer := plugintest.NewIssuer(t)
ctx := issuer.Context(t, context.Background(), "pipeline:orders", server.URL)
// In the fake server's handler: issuer.Verify(token, server.URL)
```

## Write end-to-end tests

The `plugintest` package tests your built binary over the same wire protocol Marmot uses, spawning a fresh process per call as the host does. That catches problems unit tests miss, like state that does not survive the process model:

```go
package main_test

import (
    "context"
    "testing"

    pluginsdk "github.com/marmotdata/plugin-sdk"
    "github.com/marmotdata/plugin-sdk/plugintest"
)

func TestDiscover(t *testing.T) {
    bin := plugintest.Build(t, ".") // path to the plugin main package

    result, err := bin.Discover(context.Background(), pluginsdk.RawConfig{
        "url": "https://api.kelp-data.com",
    })
    if err != nil {
        t.Fatal(err)
    }
    if len(result.Assets) == 0 {
        t.Fatal("expected assets")
    }
}
```

`Binary` also exposes `Meta`, `Validate`, and `FetchSampleData`. Pair it with a containerised instance of your source system and the test exercises the exact path Marmot takes in production.

## Run a local build

`marmot plugins dev` builds the plugin in the current directory and runs it in the same sandbox Marmot uses for community plugins; see [Create a community plugin](create-community-plugin.md).

To run a build of your own unsandboxed, as Marmot runs its core plugins, copy it into the directory Marmot scans for local plugins. The binary name must start with `marmot-plugin-`:

```bash
go build -o ~/.marmot/plugins/marmot-plugin-warehouse .
```

Marmot discovers it at startup, both the server and the CLI. Set `MARMOT_PLUGINS_DIR` if your Marmot uses a different plugins directory. A local plugin runs with the same rights as Marmot, so install only plugins you trust as much as Marmot itself.

## How plugins are loaded

Marmot looks for `marmot-plugin-*` binaries in two places at startup:

- `~/.marmot/plugins` (`MARMOT_PLUGINS_DIR`): plugins you installed manually
- `~/.marmot/plugins/cache` (`MARMOT_PLUGIN_CACHE_DIR`): core plugins Marmot downloads from `ghcr.io/marmotdata/plugins`

Local plugins load first, so a local binary shadows a downloaded core plugin with the same ID. To work on a core plugin, build it into `~/.marmot/plugins` and Marmot runs your build instead of the released one.

A community plugin is never loaded from either directory by name. Marmot downloads exactly the version an administrator approved, checks its signature and runs it in the sandbox; see [community plugins](../Plugins/community-plugins.md).

### What Marmot checks before running a plugin

A local or core plugin runs with the same rights as Marmot, so Marmot refuses any binary another user could have written. The binary and every directory above it, up to the plugins directory, must be owned by you or by root and must not be writable by other users. Group write is accepted only for your own group. `go build` and `mkdir` produce these permissions by default; if Marmot refuses a plugin, the log names the file or directory to fix, usually with `chmod go-w`.

Marmot records each binary's SHA-256 when it loads it and checks it again on every launch, so a binary replaced while Marmot is running is refused until the next restart. Each plugin process talks to Marmot over a Unix socket using mutual TLS with certificates generated for that process alone. It inherits Marmot's environment without the `MARMOT_` variables, which hold Marmot's own secrets such as its encryption key.

## Publish to an OCI registry

The [plugin release action](https://github.com/marmotdata/plugin-release-action) builds, signs and checks a community plugin release. To push a local plugin to any OCI registry yourself, use [oras](https://oras.land). Build one binary per platform first, then:

```bash
REPO=ghcr.io/kelp-data/plugins/warehouse
VERSION=0.1.0

for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  os=${platform%/*}
  arch=${platform#*/}
  gzip -c "dist/warehouse_${os}_${arch}/marmot-plugin-warehouse" > marmot-plugin-warehouse
  oras push "$REPO:$VERSION-$os-$arch" \
    --artifact-type application/vnd.marmot.plugin.v1 \
    --artifact-platform "$platform" \
    marmot-plugin-warehouse:application/vnd.marmot.plugin.v1+gzip
done

oras manifest index create "$REPO:$VERSION" \
  "$VERSION-linux-amd64" "$VERSION-linux-arm64" "$VERSION-darwin-amd64" "$VERSION-darwin-arm64"
```

That pushes one manifest per platform and an index that ties them together. Drop the platforms you do not build for.

### Install a published local plugin

On the machine running Marmot, pull the binary into the plugins directory and restart Marmot:

```bash
tmp=$(mktemp -d)
oras pull ghcr.io/kelp-data/plugins/warehouse:0.1.0 --platform linux/amd64 -o "$tmp"
gunzip -c "$tmp/marmot-plugin-warehouse" > ~/.marmot/plugins/marmot-plugin-warehouse
chmod +x ~/.marmot/plugins/marmot-plugin-warehouse
```

Marmot loads every `marmot-plugin-*` binary in `~/.marmot/plugins` (or `MARMOT_PLUGINS_DIR`) at startup, so the plugin is available after a restart.

## Next steps

- [Plugin manifest reference](plugin-manifest-reference.md): every permission and check code.
- [Add a sign-in to your plugin](add-sign-in.md): OAuth, GitHub, Marmot's identity and AWS roles.
- [Plugin updates](../Configure/plugin-updates.md): how released core plugins reach existing installs.
