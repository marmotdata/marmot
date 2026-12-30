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

Pass `ctx` to everything `Discover` and the other calls wait on. It is cancelled when Marmot stops waiting for the call and when Marmot itself is killed. In that second case the plugin has five seconds to return from its calls, then the SDK ends the process. This works on Linux, macOS and Windows, in plugins built with a plugin SDK newer than v0.1.4.

For a community plugin, Marmot treats `Validate` as a yes or no answer. It runs the plugin with the config the pipeline holds. From the config `Validate` returns, Marmot keeps only defaults for settings the pipeline leaves out, and never `audience` or a setting a network, file or sign-in rule reads.

A `Source` can also implement `Querier`, which lets Marmot run read-only data queries against the source:

```go
type Querier interface {
    PlanQuery(ctx context.Context, config RawConfig, req QueryRequest) (*QueryPlan, error)
    ExecuteQuery(ctx context.Context, config RawConfig, req QueryRequest, emit func(chunk QueryResultChunk) error) error
}
```

`PlanQuery` reports which assets a statement would read, as MRNs, without running it. Marmot checks those against what the caller may query before it calls `ExecuteQuery`, so `PlanQuery` must have no side effects and should refuse anything that isn't a read. `ExecuteQuery` runs the statement and sends the rows back in chunks through `emit`, with the column names in the first one. `Serve` detects the interface, so there's nothing to register.

A `Source` can also implement `DataFetcher`, which returns the sample rows Marmot shows on an asset's page. `Serve` detects it the same way.

A `Source` can also implement `Toolset`, which offers tools that Marmot tasks call to change the systems the plugin catalogs. `Tools` returns the manifest, `PlanTool` previews a change without making it and `ExecuteTool` makes it. Every parameter is a typed, bounded scalar:

| Type | Bounds |
| --- | --- |
| `ParamString` | `MaxLength` in bytes, required, and an optional `Pattern` the whole value must match. `Multiline` allows line breaks and tabs |
| `ParamInt` | `Min` and `Max`, both required |
| `ParamBool` | None |
| `ParamEnum` | `Enum`, the values allowed |

Most string parameters declare `MaxLength: pluginsdk.MaxStringParamLength`, which is 1024 bytes. A parameter that carries a document, such as the text of a page a tool writes, can declare up to `pluginsdk.MaxLongStringParamLength`, which is 64 KiB. `Serve` refuses to start with a larger bound, and a value longer than the bound the parameter declares is refused before the plugin sees it. The bound is part of the tool manifest, so raising it on a community plugin needs a new approval. A parameter for the text of a page looks like this:

```go
pluginsdk.ToolParam{
    Name:        "text",
    Description: "The page's new text, in Markdown",
    Type:        pluginsdk.ParamString,
    Required:    true,
    MaxLength:   pluginsdk.MaxLongStringParamLength,
    Multiline:   true,
}
```

When the caller leaves out an optional parameter and your tool picks the value, show what it picked in the plan's `Before` and `After`, including anything the change takes away. Marmot compares them to decide whether an approval in advance covers the change.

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

| Tag | Effect |
| --- | --- |
| `json` | The setting's name |
| `label` | The label in the form, in sentence case, such as `label:"Pull requests"`. Without it the label is the `json` name in sentence case, keeping initialisms such as URL and ID |
| `description` | A tooltip beside the field. Keep it to one or two plain sentences and never name config keys in it, because people see labels |
| `validate` | Validation rules such as `required`, `min` and `max`. `required` marks the field required, and `oneof=a b c` renders a dropdown |
| `sensitive:"true"` | Renders a password field and masks the value |
| `hidden:"true"` | Keeps the field in the spec, so Marmot still encrypts and masks it, but leaves it out of the form |
| `file:"true"` | The value is a path the plugin reads on its own machine, such as a token or certificate file. Tag every such setting: a host that runs plugins for other people refuses a path it has not allowed |
| `default` | The default value |
| `group` | The form section the field belongs to |
| `show_when` | Shows the field only while another field meets a condition |

The `default` tag pre-fills the UI form, but configs written manually (a CLI ingest file, for example) skip the form. Call `pluginsdk.ApplyDefaults(config, rawConfig)` in `Validate` so the defaults apply either way: it sets every field with a `default` tag whose key is absent from the raw config. Tag values are parsed as JSON (`default:"true"`, `default:"30"`, `default:"[\"a\",\"b\"]"`); values that are not valid JSON apply verbatim to string fields (`default:"production"`).

`BaseConfig` adds the standard `tags`, `external_links`, `filter` and `zone` fields every plugin supports. Filtering is applied by Marmot after discovery; your plugin only needs to carry the config. `zone` goes into your assets' MRNs through `AssetMRN`; see [Name assets with MRNs](#name-assets-with-mrns).

### Form sections

Fields without a `group` come first, so leave the settings needed to connect untagged. Other groups follow as expanded sections in the order they first appear, except `Advanced`, which is collapsed at the bottom. A group whose fields are all booleans renders as a checklist. On an inline embedded struct, the tag applies to every field inside it that doesn't set its own. Use these group names so sections read the same across plugins:

| Group | For |
| --- | --- |
| `Authentication` | Other ways to sign in, tokens and TLS |
| `Discovery` | What to discover and which resources to include or skip |
| `Advanced` | Tuning such as page sizes, limits, timeouts and statistics |
| `AI enrichment` | Settings that call an AI service during discovery |

### Conditional fields

A `show_when` tag shows a field only while another field meets a condition:

| Tag | Shown while |
| --- | --- |
| `show_when:"branches:active"` | `branches` equals `active` |
| `show_when:"branches:equals:active"` | The same, spelt out |
| `show_when:"branches:not_equals:all"` | `branches` is anything but `all` |
| `show_when:"connection:set"` | `connection` has a non-empty value |
| `show_when:"connection:unset"` | `connection` is empty or absent |

A second part naming an operator is always the operator, so a field shown when another equals the literal `set` is `show_when:"mode:equals:set"`. Everything after the first colon, or after the operator, is the value, colons included. A tag that doesn't parse panics when the spec is generated, so a typo stops the plugin at startup.

The field named is a sibling, or a top-level field when no sibling has that name. Call `pluginsdk.ValidateConfigSpec(spec)` in a test to check that every `show_when` names a field that exists. In the JSON spec, equals is sent without an `operator`, so it reads the same to hosts that predate operators.

### Adjust a generated spec

`DeriveSpec` generates the spec and then applies options to it, for a field that comes from an embedded struct or a config shared with another plugin:

```go
spec := pluginsdk.DeriveSpec(Config{},
    pluginsdk.Hide("tls"),
    pluginsdk.Override("zone",
        pluginsdk.Description("The region the warehouse runs in"),
        pluginsdk.Group("Advanced")),
)
```

`Hide` removes fields, and `Override` changes one field with `Description`, `Group` or `Placeholder`. Name a nested field by its path, such as `authentication.type`. An option that names a field the spec doesn't have panics.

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

`pluginsdk.Brokered()` reports whether the plugin runs this way. Outside the sandbox the helpers return the standard library's dialer, resolver and HTTP transport.

### Connect to a server with a self-made certificate

A server at home usually has a certificate no authority signed. Let people trust it by its fingerprint, and never offer to switch the check off:

```go
trust := pluginsdk.CertificateTrust{
    Product:     "Proxmox",
    Where:       "the one Proxmox shows under System, Certificates",
    Fingerprint: config.Fingerprint,
}
transport := pluginsdk.HTTPTransport(ctx)
transport.TLSClientConfig = trust.TLSConfig()

resp, err := (&http.Client{Transport: transport}).Do(req)
if err != nil {
    return trust.Explain(err)
}
```

Without a fingerprint the usual checks apply. When they fail, `Explain` returns a `*pluginsdk.CertificateError` that shows the fingerprint and says where to compare it. With a fingerprint the plugin connects to exactly that certificate. When the server shows another one, the run fails before anything is sent.

Name the config field `certificate_fingerprint` and check it with `pluginsdk.ParseFingerprint` in `Validate`. Return the error from `Discover` as it is or wrapped with `%w`, so that Marmot can read the fingerprint from it. `Where` finishes the sentence "compare it with" and should name a place on the server itself.

The credential helpers refuse credentials from the machine itself in the sandbox with `pluginsdk.ErrAmbientCredentials`. The ones they accept send their requests through Marmot like every other connection:

| Helper | Accepted | Refused |
| --- | --- | --- |
| `AWSConfig.NewAWSConfig` | `id` and `secret`; `role_arn` with Marmot's identity; a `profile` from the files in `SharedConfigFiles` and `SharedCredentialsFiles`; each with or without `then_assume` | The default chain, `use_default`, a `profile` from the home directory and the instance metadata service |
| `GCPCredentials.TokenSource` | `credentials_json`, a `credentials_file` the plugin may read, or `workload_identity_provider` with Marmot's identity | Application Default Credentials |
| `AzureCredentials.Credential` | `tenant_id` with `client_id`, with Marmot's identity | `use_default` |
| `IdentityToken` and the `Identity...` helpers | Marmot's identity token | A call whose config doesn't sign in with it |

Outside the sandbox `SharedConfigFiles` and `SharedCredentialsFiles` are ignored. See [Add a sign-in to your plugin](add-sign-in.md#aws-roles) for AWS roles and profiles.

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

When your plugin reads another catalog and only knows a technology by name, such as an OpenMetadata service type, look it up with `projection.Lookup` from `github.com/marmotdata/plugin-sdk/mrn/projection`. It returns the provider and naming that technology's own plugin uses, so your assets merge with that plugin's:

```go
p, _ := projection.Lookup("Postgres")
target := p.TableMRN("Table", "shop", "public", "orders").String()
// mrn://asset/table/postgresql/shop.public.orders
```

Pass the levels as database, schema and name, with an empty string for a level your catalog doesn't have. The second result is false for a technology the table doesn't know, which keeps its own name as the provider and every level in the MRN.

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

### Keep what a run could not read

Marmot removes the assets a successful run no longer sends. When your plugin can't read one part of the source, such as a server that is off, name that part in `NotRead` instead of failing the run:

```go
result.NotRead = append(result.NotRead,
    pluginsdk.NotRead{Under: nodeMRN, Reason: "The node pve2 is off."},
    pluginsdk.NotRead{Type: "Tunnel", Reason: "The token can't read tunnels. Add the permission Cloudflare Tunnel Read."},
)
```

Marmot keeps what earlier runs of the pipeline sent of each part, with its links and documentation, and shows the run as succeeded with a warning.

| Field | What it covers |
| --- | --- |
| `Under` | The asset with this MRN and everything inside it, by the `CONTAINS` edges your plugin sent before. The run doesn't have to send the asset itself. Use the MRN earlier runs sent it with, or Marmot can't tell what is inside. |
| `Type` | Every asset of this type and everything inside them. With `Under` as well, only those under that asset. |
| `Reason` | Which part wasn't read, why, and what to do about it when there is something, in full sentences. Marmot adds how many assets it kept. |

An asset may be in an unread part without any run having told so. While a part with `Under` is unread, Marmot therefore also keeps every other asset the run didn't send, of that `Type` if you give one. It removes only those last seen inside another asset of the same type as `Under` that this run did send. An asset sent outside any holder of that type, while its old holder was named in `Under` without a `Type`, still counts as last seen in the old one. It goes when a later run with a part unread sends that holder but not the asset. The warning counts the rest as assets that may belong to the part.

These assets stay until a run reads everything. If a part can never be read, such as a namespace the token has no access to, tell people in `Reason` how to end that: give access, or leave the part out with a filter so that your plugin no longer names it.

Five rules keep the catalog right:

- **Leave the assets you couldn't read out of `Assets`.** What you send counts as read, and replaces what Marmot knew. An asset that moved to a part you did read is sent as usual, and its old `CONTAINS` edge goes.
- **Name a part only while the source still lists it.** A node that was removed from the cluster is not unread, and naming it keeps its assets, and any that may be in it, for good.
- **Name everything the source still lists there, not only what holds it.** A guest may have moved to a server after the last run and before that server went off. Marmot still knows it under its old server, so name the guest as well as the server.
- **Name what you leave out on purpose.** Marmot can't tell an asset you left out, because only some people may see it, from one that wasn't read. While a part is unread, or when you send no other asset of its type, send that asset with its `MRN`, `Type`, `Providers` and `AttachOnly`, and no `Name`. Marmot then removes it with everything only it held.
- **Return an error when nothing could be read.** A result with unread parts and nothing else fails the run.

Once your plugin names every part it can't read, add `"Unread Parts"` to `Features` in its `Meta`. Without it, Marmot can't tell an empty container from an unread one, so a container that a run sends with nothing in it keeps what it held before. A run that finds no asset at all keeps everything either way, as a login that lost its rights looks the same. For the same reason, Marmot keeps the assets of a type when a run finds none of it and the pipeline had two or more. So you don't have to guess whether a list that came back empty was read: name it only when something else shows that it wasn't.

A Marmot release from before `NotRead` can't keep the part. The SDK then turns the result into an error, so the run fails with your reasons and nothing is removed.

### Add to assets other plugins own

Set `AttachOnly` on an asset your plugin describes but does not discover, such as the table a data contract or an imported catalog entry covers. Send it at the MRN the owning plugin gives the asset:

```go
asset.AttachOnly = true
```

Marmot adds your plugin's description, metadata and tags to the asset only when another source already holds it. When nothing else does, or only an OpenLineage event has mentioned it, the run reports the asset as skipped and creates nothing. Your details land on the first run after the owning plugin catalogs the asset. When your plugin stops sending the asset, or the owning plugin stops finding it, your contribution is withdrawn like any other. An attach-only asset never moves an asset listed in `PreviousMRNs`. Marmot releases before attach-only existed ignore the field and create the asset.

To only link to an asset another plugin owns, send the lineage edge without the asset. While the catalog doesn't hold the other asset, the run records the edge as `waiting` and still succeeds. The link appears on your plugin's first run after the owning plugin catalogs the asset, and goes when that asset goes.

### Say what an asset is reached by and what it names

Two plugins can describe two ends of one thing without knowing of each other: Grafana's data source has the address of a server, and Kubernetes has the Service behind that address. Say what an asset is reached or named by in `AnswersTo`, and what it names in `PointsAt`:

```go
if address, ok := pluginsdk.HostIdentifier("loki.example.com:3100"); ok {
    service.AnswersTo = append(service.AnswersTo, address)
}
if address, ok := pluginsdk.HostIdentifier(dataSource.URL); ok {
    asset.PointsAt = append(asset.PointsAt, address.As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress))
}
```

Marmot links two assets when exactly one answers to what the other points at. Send only what the source states, never a guess from a name.

| Constructor | Takes |
| --- | --- |
| `HostIdentifier` | A host name or IP address with its port, or a URL |
| `RepositoryIdentifier` | The address of a code repository, over HTTPS or SSH |
| `ImageIdentifier` | A container image; its tag and digest are left out |
| `VolumeIdentifier` | A server and a path it shares |
| `ObjectIdentifier` | The levels of a name in its own system, such as `"namespace", "media"` |

Each returns `false` for a value it can't read, and leaves out user names, passwords and query strings. The SDK cleans everything again before it leaves the plugin.

- **Scope**: private IP addresses, one-word names and names such as `loki.monitoring.svc` mean something in one place only. An asset that answers to one must say where with `In`, such as `address.In("kubernetes:" + clusterID)`. Use an ID that stays the same and differs between places. `NeedsScope` reports whether a value needs one.
- **Names a query holds**: when your source knows which server a query asks but not which place that server is in, point at the object with the server as its scope, such as `namespace.In("host:loki.monitoring.svc/3100")`. Marmot looks for the object in the place where that address is answered, and links nothing when it can't tell.
- **Where the source runs**: set `ReachedAt` on the result to the host in the settings and the IP address the connection went to. Marmot works out from them which cluster the source is in, so that the names it uses there can be followed.
- **Limits**: 200 of each for an asset. What is over is left out, and the run says so.
- **Community plugins**: an asset can answer to hosts the plugin connected to in the run and to objects, which Marmot keeps apart for each plugin. It can point at anything.

Marmot releases before these fields ignore them.

### Keep secrets out of addresses

An address in a source's settings can hold a user name, a password or a token. Clean it before you store it in metadata, a link or a description:

| Function | Keeps |
| --- | --- |
| `CleanAddress(address, withPath)` | The scheme, host and port, and the path when you ask for it |
| `CleanAddressesIn(text)` | The text, with every address in it cleaned |
| `CleanWebLink(link)` | A link to a page with its query, without the settings that are secrets |
| `CleanAddressName(address)` | An address you name an asset after, as its source writes it, without a user or secret settings |

Each returns an empty string for an address it can't read. Leave the address out then, and don't write it to a log or an error.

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
| `is_primary_key` | bool | `true` marks the column as part of the primary key. `primary_key` is also accepted. |
| `is_sorting_key` | bool | `true` adds a Sorting Key annotation. |
| `description` | string | Column description. `comment` is also accepted. |
| `default_expression` | any | Shown as the column default. |

Only `column_name` and `data_type` are required. Any other keys you emit are preserved in the Raw view but ignored by the Formatted view.

`Column` also carries `is_foreign_key` and `is_pii` (both `bool`, omitted when false). They are recorded ahead of column-level lineage and governance work; the Formatted view does not render them yet, so for now they show only in the Raw view.

Pick one spelling per key and stay consistent. The accepted aliases (`primary_key` for `is_primary_key`, `comment` for `description`, the string form of `is_nullable`) exist because the core plugins predate a single convention; the Formatted view reads all of them so every plugin renders correctly. New plugins should prefer the keys in the [Column schema](#column-schema) table.

## Glossary terms

A plugin that reads a curated glossary returns it in `DiscoveryResult.GlossaryTerms`, and its manifest declares the `glossary` capability. Marmot identifies a term by `Name`, so keep names unique and stable across runs:

| Field | Type | Meaning |
| --- | --- | --- |
| `Name` | string | The term's name, unique across what the plugin sends. |
| `Definition`, `Description` | string | What the term means. A term with no definition is defined by its name. |
| `Parent` | string | The `Name` of the term this one sits under. |
| `Synonyms`, `Tags` | []string | Other names for the term, and its tags. |
| `Metadata` | map | Anything else the source records. |
| `RelatedTerms` | []string | The `Name`s of terms that sit beside this one. Marmot links each both ways and skips a name it does not hold. Needs SDK v0.1.3. |
| `AssetMRNs` | []string | MRNs of assets the term describes. Marmot links the term to each asset it already holds, including assets the same run returns, and skips the rest. Needs SDK v0.1.3. |

Return every term on every run. A term the pipeline returned before and no longer returns is deleted after a successful run, unless another pipeline still sends it or someone created or edited it in Marmot.

## Sign in with Marmot's identity

A plugin whose system can trust an external issuer can sign in with [Marmot's identity](../workload-identity.md) instead of a password or key. List the ways to sign in in `Meta.SignIn`, and embed `pluginsdk.Federation` in the config. A method with `Identity: pluginsdk.SignInIdentityMarmot` declares in `Federation` how the system takes the token, which also decides the token's audience:

| `Kind` | The system | Audience | Read the token with |
| --- | --- | --- | --- |
| `cloud-sts` | Swaps it at AWS, Google Cloud or Azure for the cloud's credentials | The cloud's own | `AWSIdentitySignIn()`, `GCPIdentitySignIn()` or `AzureIdentitySignIn()` and the SDK's cloud configs |
| `bearer` | Takes it on each request | The origin of the URL in the `AudienceFrom` setting | `pluginsdk.IdentityBearerTransport` |
| `client-assertion` | Takes it as a client assertion at its OAuth token endpoint | The same | `pluginsdk.IdentityClientAssertion` |
| `token-exchange` | Swaps it for its own token at its OAuth token endpoint | The same | `pluginsdk.IdentityTokenExchange` |

Each `SignInMethod` has a `Label`, a one-line `Description` of what the person does, and the settings it asks for in `Fields` and `Required`. Name a setting by its path: `url`, or `credentials.role_arn` for one inside an object. Marmot offers the methods as a choice and asks only for the chosen one's settings.

The cloud helpers describe the SDK's `credentials` object. For cloud settings kept under another name, use `AWSIdentitySignInAt(path)`, `GCPIdentitySignInAt(path)` or `AzureIdentitySignInAt(path)`.

Marmot derives the audience from these declarations with `pluginsdk.DeriveAudience`, never from the audience a config asks for, so a source pointed at another server gets no token yours would accept. Call `DeriveAudience` in `Validate` too, and write the result back with `pluginsdk.SetAudience`. A community plugin's `Validate` can't set it: Marmot sets the audience itself when the pipeline's stored settings fill in every required setting of a `FederationCloudSTS` method, and otherwise keeps `audience` only from the stored settings. Read the current token with `pluginsdk.IdentityToken(ctx)`, or hand `pluginsdk.IdentityTokenFile(ctx)` to a client that re-reads a file.

`Trust` lists the steps that make the system trust Marmot. Marmot fills in `{{issuer}}`, `{{issuer_host}}`, `{{jwks_uri}}`, `{{subject}}`, `{{audience}}` and `{{config.<setting>}}` on the add source form. Check the declarations in a test with `pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec)`.

A method with `Identity: pluginsdk.SignInIdentityKubernetes` uses the service account of the cluster Marmot runs in, which the plugin finds on its own.

### Send the token

A system that takes the token itself gets it through one of these helpers. Each sends it only to the origin of the config's audience, so a redirect or another setting never carries it elsewhere:

| Helper | `Kind` | What it does |
| --- | --- | --- |
| `IdentityBearerTransport(ctx, audience, base)` | `bearer` | An `http.RoundTripper` that adds `Authorization: Bearer <token>`, read again for each request |
| `IdentityHeaderTransport(ctx, audience, header, prefix, base)` | `bearer` | The same, in a header of the system's own |
| `IdentityClientAssertion(ctx, ClientAssertionConfig)` | `client-assertion` | An `oauth2.TokenSource` that uses the token as the client assertion (RFC 7523) |
| `IdentityTokenExchange(ctx, TokenExchangeConfig)` | `token-exchange` | An `oauth2.TokenSource` that swaps the token for the system's own (RFC 8693) |

### Sign in to a cloud database

A database a cloud manages takes a short-lived password made from the cloud's credentials:

1. Keep `AWSDatabaseIdentity`, `GCPDatabaseIdentity` and `AzureDatabaseIdentity` in `aws`, `gcp` and `azure` settings.
2. Declare `AWSDatabaseSignIn()`, `GCPDatabaseSignIn()` and `AzureDatabaseSignIn()` in `Meta.SignIn`. Each takes the engine's own trust steps, such as creating the database user.
3. Call `pluginsdk.FederateDatabase(raw, ...)` in `Validate`. It checks that the config fills in at most one cloud and derives that cloud's audience.
4. Ask `pluginsdk.DatabasePassword` for the password each time a connection opens.

On AWS the password is an RDS IAM authentication token, and on Google Cloud a Cloud SQL sign-in token of a service account. On Azure it is an Entra ID token for `pluginsdk.AzureOSSRDBMSScope` (Azure Database for PostgreSQL and MySQL) or `pluginsdk.AzureSQLScope` (Azure SQL). A config that fills in no cloud keeps its own password, and `DatabasePassword` returns `ok` false.

### Test a sign-in

`plugintest.NewIssuer(t)` starts a fake issuer that publishes a discovery document and key set and mints tokens shaped as Marmot's:

```go
issuer := plugintest.NewIssuer(t)
ctx := issuer.Context(t, context.Background(), "pipeline:orders", server.URL)
// In the fake server's handler: issuer.Verify(token, server.URL)
```

`issuer.Context` gives a call context carrying a token, and `issuer.Verify` checks a token as the system would. For a built binary, `issuer.Minter(subject)` is the minter to put on the call's context, and `issuer.Handler(subject, audience)` is the `IdentityHandler` for a binary opened in the sandbox's brokered mode.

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

### Test against the manifest

To check that the plugin connects only where its manifest allows, open it with a handler that allows only what the manifest declares:

```go
manifest, err := pluginsdk.ParseManifest(manifestYAML)
require.NoError(t, err)
bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{
    DialHandler: plugintest.Allow(manifest.Permissions, config),
})
result, err := bin.Discover(ctx, config)
```

`plugintest.Allow` checks host names and ports against the permissions and refuses the rest with an error that names the connection. `plugintest.AllowUnix` does the same for Unix sockets, as the `UnixDialHandler`. Neither confines the process, so a connection made without the SDK's helpers still succeeds in such a test; `marmot plugins dev` runs the real sandbox.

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
