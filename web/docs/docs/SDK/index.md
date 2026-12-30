---
sidebar_position: 1
---

# SDK

The Marmot SDK is a typed client for the REST API, available in **Python**, **Go** and **TypeScript**. Authentication resolves automatically from environment variables, cached OAuth tokens or workload identity.

import { Tabs, TabPanel, TipBox } from '@site/src/components/Steps';

To build an agent on the catalog, [Marmot for agents](../Agents/index.md) has ready-made tools and lineage capture on top of the SDK. For a language without an SDK, use the [REST API](/api) directly.

## Install

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```bash
pip install marmot-sdk
```

Requires Python 3.10+. Package name is `marmot-sdk`, import name is `marmot`.

</TabPanel>

<TabPanel value="go">

```bash
go get github.com/marmotdata/marmot/sdk/go
```

Requires Go 1.27+. Import path is `github.com/marmotdata/marmot/sdk/go`, package name is `marmot`.

</TabPanel>

<TabPanel value="ts">

```bash
pnpm add @marmotdata/sdk
```

Requires Node 18+. ESM and CJS builds ship together with bundled types.

</TabPanel>

</Tabs>

## Authenticate

Every SDK resolves credentials from the same priority chain, so the same code runs locally, in CI and in production without branching on environment:

1. **Explicit arguments.** `api_key` / `token` passed to `connect()` or `NewClient()`.
2. **Environment variables.** `MARMOT_API_KEY`, `MARMOT_TOKEN`, `MARMOT_HOST`, `MARMOT_CONTEXT`.
3. **Cached OAuth token.** Written to `~/.config/marmot/credentials.json` by `marmot login`.
4. **Workload identity.** GitHub Actions OIDC, GCP metadata or a Kubernetes service-account token. No API key needed.

If no credential resolves, the SDK raises an `AuthError` so misconfiguration fails fast.

Log in for local use:

```bash
marmot login http://localhost:5173
```

Then construct a client:

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, UsersApi

# Resolves host and credential from the chain
client = AuthenticatedApiClient.connect()

# Or supply them explicitly
client = AuthenticatedApiClient.connect(
    host="https://marmot.example.com", api_key="..."
)

me = UsersApi(client).get_users_me_sync()
print(me.name, "via", client.credential.source)
```

</TabPanel>

<TabPanel value="go">

```go
package main

import (
    "context"
    "log"
    "os"

    marmot "github.com/marmotdata/marmot/sdk/go"
)

func main() {
    ctx := context.Background()

    // Resolves from the chain
    client, err := marmot.NewClient(marmot.ClientOptions{})
    if err != nil {
        log.Fatal(err)
    }

    // Or pass credentials explicitly
    client, err = marmot.NewClient(marmot.ClientOptions{
        Host:   "https://marmot.example.com",
        APIKey: os.Getenv("MARMOT_API_KEY"),
    })
}
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

// Resolves from the chain
const client = await connect();

// Or pass an API key explicitly
const explicit = await connect({
  baseUrl: "https://marmot.example.com",
  apiKey: "...",
});
```

</TabPanel>

</Tabs>

The following sections all assume `client` (and `ctx` for Go) is already constructed as shown in [Authenticate](#authenticate).

<TipBox>

**Python:** one `AuthenticatedApiClient` is shared by every generated `*Api` class, which
you construct around it: `UsersApi(client)`, `AssetsApi(client)`, and so on. Method names
follow the operation: `get_assets_id`, `post_lineage_batch`. Each exists twice, as a
coroutine and with a `_sync` suffix that runs it on a shared event loop, so the snippets
below stay synchronous. Request bodies are pydantic models from `marmot.generated.models`,
and failures raise `marmot.errors` types (`NotFoundError`, `AuthError`, `ValidationError`,
`RateLimitError`, `ServerError`) rather than returning a status code.

</TipBox>

## Search

One unified search across assets, glossary terms, teams and data products. Returns a typed `SearchResponse` with facets, results and pagination.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, SearchApi

client = AuthenticatedApiClient.connect()

results = SearchApi(client).get_search_sync(q="orders", types=["Table", "Topic"], limit=20)
print(f"{results.total} matches")
for hit in results.results or []:
    print(hit.name, "-", hit.type.value if hit.type else "unknown")
```

</TabPanel>

<TabPanel value="go">

```go
import (
    "fmt"

    marmot "github.com/marmotdata/marmot/sdk/go"
)

results, err := client.Search.Query(ctx, "orders", marmot.SearchOptions{
    Types: []string{"Table", "Topic"},
    Limit: 20,
})
if err != nil {
    return err
}
for _, hit := range results.Results {
    fmt.Println(hit.Name, hit.Metadata["mrn"])
}
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const results = await client.search("orders", {
  types: ["Table", "Topic"],
  limit: 20,
});
for (const hit of results.results ?? []) {
  console.log(hit.name, hit.metadata?.mrn);
}
```

</TabPanel>

</Tabs>

Marmot accepts both free-text queries and a structured query language (`@type: "Table" AND @provider: "postgres"`). See the [Query Language guide](/docs/queries) for the full grammar.

## Assets

Every catalog entry is an Asset. The Assets resource covers CRUD, lookup by natural key, search, summary aggregates and tag management.

### Fetch by ID

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AssetsApi, AuthenticatedApiClient

client = AuthenticatedApiClient.connect()

asset = AssetsApi(client).get_assets_id_sync(id="01HX...")
print(asset.name, asset.mrn)
```

</TabPanel>

<TabPanel value="go">

```go
import "fmt"

asset, err := client.Assets.Get(ctx, "01HX...")
if err != nil {
    return err
}
fmt.Println(asset.Name, asset.Mrn)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const asset = await client.assets.get("01HX...");
console.log(asset.name, asset.mrn);
```

</TabPanel>

</Tabs>

### Lookup by natural key

When you know an asset by `(type, service, name)` but not its ID, `lookup` resolves it. `find` does the same but returns `nil` / `None` instead of raising on a miss.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AssetsApi, AuthenticatedApiClient
from marmot.errors import NotFoundError

assets = AssetsApi(AuthenticatedApiClient.connect())

asset = assets.get_assets_lookup_type_service_name_sync(
    type="Table", service="postgres", name="orders"
)

# A missing asset raises rather than returning None
try:
    assets.get_assets_lookup_type_service_name_sync(
        type="Table", service="postgres", name="nope"
    )
except NotFoundError:
    asset = None
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

asset, err := client.Assets.Lookup(ctx, marmot.LookupInput{
    Type:    "Table",
    Service: "postgres",
    Name:    "orders",
})
if err != nil {
    return err
}

// nil, nil on 404 instead of an error
maybe, err := client.Assets.Find(ctx, marmot.LookupInput{
    Type:    "Table",
    Service: "postgres",
    Name:    "orders",
})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const asset = await client.assets.lookup({
  type: "Table",
  service: "postgres",
  name: "orders",
});
// null on 404 instead of throwing
const maybe = await client.assets.find({
  type: "Table",
  service: "postgres",
  name: "orders",
});
```

</TabPanel>

</Tabs>

### Search and summary

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AssetsApi, AuthenticatedApiClient

assets = AssetsApi(AuthenticatedApiClient.connect())

hits = assets.get_assets_search_sync(
    q="customer",
    types=["Table"],
    services=["postgres"],
    tags=["pii"],
    limit=50,
)
summary = assets.get_assets_summary_sync()  # totals by type, provider, tag
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

hits, err := client.Assets.Search(ctx, marmot.AssetSearchOptions{
    Query:     "customer",
    Types:     []string{"Table"},
    Providers: []string{"postgres"},
    Tags:      []string{"pii"},
    Limit:     50,
})
summary, err := client.Assets.Summary(ctx)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const hits = await client.assets.search({
  query: "customer",
  types: ["Table"],
  providers: ["postgres"],
  tags: ["pii"],
  limit: 50,
});
const summary = await client.assets.summary();
```

</TabPanel>

</Tabs>

### Places

Marmot sorts what your sources list into places: data products, containers such as schemas and namespaces, and words that names begin with. A place has at least three assets, and each asset says which rule put it there. In Python, the generated land API reads them:

```python
from marmot import AuthenticatedApiClient, LandApi

land = LandApi(AuthenticatedApiClient.connect())

overview = land.get_land_sync()  # the largest places and how many assets are in none
sales = land.get_land_place_sync(overview.places[0].id)
for asset in sales.members:
    print(asset.name, asset.rule)
```

For Go and TypeScript, call `GET /api/v1/land` and `GET /api/v1/land/{id}` in the [REST API](/api). `GET /api/v1/land/where?ids=` returns the places of up to 100 assets. Marmot updates places after each pipeline run. It sorts the whole catalog again only while the catalog is new and growing fast, or when a new source comes and one place then holds more than half of everything.

### Create, update, delete

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AssetsApi, AuthenticatedApiClient
from marmot.generated.models import CreateAssetRequest, UpdateAssetRequest

assets = AssetsApi(AuthenticatedApiClient.connect())

created = assets.post_assets_sync(
    create_asset_request=CreateAssetRequest(
        name="orders",
        type="Table",
        providers=["postgres"],
        metadata={"owner": "data-eng"},
    )
)

updated = assets.put_assets_id_sync(
    id=created.id,
    update_asset_request=UpdateAssetRequest(description="Customer orders"),
)
assets.delete_assets_id_sync(id=created.id)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

created, err := client.Assets.Create(ctx, marmot.CreateAssetInput{
    Name:      "orders",
    Type:      "Table",
    Providers: []string{"postgres"},
    Tags:      []string{"pii"},
})
if err != nil {
    return err
}

_, err = client.Assets.Update(ctx, created.ID, marmot.UpdateAssetInput{
    Description: "Customer orders",
})

// Patch writes every field that isn't nil, so it can also clear one.
_, err = client.Assets.Patch(ctx, created.ID, marmot.AssetPatch{
    Tags:            []string{},
    UserDescription: new(""),
})
err = client.Assets.Delete(ctx, created.ID)
```

`Update` skips empty text, so it can't clear a description, and it skips `Active: false` on a service account. Use `Patch` for both. Data products, glossary terms, teams, users and service accounts have the same two methods.

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const created = await client.assets.create({
  name: "orders",
  type: "Table",
  providers: ["postgres"],
  metadata: { owner: "data-eng" },
});

const updated = await client.assets.update(created.id!, {
  description: "Customer orders",
});
await client.assets.delete(created.id!);
```

</TabPanel>

</Tabs>

### Tag management

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AssetsApi, AuthenticatedApiClient
from marmot.generated.models import TagRequest

assets = AssetsApi(AuthenticatedApiClient.connect())

assets.post_assets_tags_id_sync(id=asset_id, tag_request=TagRequest(tag="pii"))
assets.delete_assets_tags_id_sync(id=asset_id, tag_request=TagRequest(tag="pii"))
```

</TabPanel>

<TabPanel value="go">

```go
err := client.Assets.AddTag(ctx, assetID, "pii")
if err != nil {
    return err
}
err = client.Assets.RemoveTag(ctx, assetID, "pii")
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

await client.assets.addTag(assetId, "pii");
await client.assets.removeTag(assetId, "pii");
```

</TabPanel>

</Tabs>

### See what is wrong now

If a Grafana pipeline has the tool that lists alerts switched on, Marmot knows which alerts are firing and which assets they name. If a Kubernetes pipeline has **List what is unhealthy** switched on, Marmot knows which workloads are crash looping, can't pull an image, ran out of memory, find no node, lack a config map, secret or volume, have a stuck rollout or a failed job. The generated Python API reads this for one asset or, without `asset_id`, for all of them:

```python
from marmot import AssetsApi, AuthenticatedApiClient

assets = AssetsApi(AuthenticatedApiClient.connect())

report = assets.list_health_statements_sync(asset_id="0a1b2c3d")
print(report.state)
for statement in report.statements or []:
    print(statement.name, statement.since, statement.read_at)
```

| State | Meaning |
|---|---|
| `wrong` | An alert is firing, or Kubernetes says that something is wrong |
| `nothing_reported` | Every source was read and none reports anything. Something can still be wrong |
| `not_known` | A source couldn't be read in the last 3 minutes or had more to say than one read returns, or an alert rule had no data or failed |
| `not_read` | No source is read |

`since` is the time the source gives. When `since_known` is false the source gives none, and `since` is when Marmot first read it.

An alert only counts for an asset if its labels name exactly that asset, and what Kubernetes says only for assets of the same pipeline. Names and texts are left out for people who can't use the pipeline's tools. An alert that somebody silences, or whose rule is paused, counts as ended.

Marmot reads at most 20 Grafana and 20 Kubernetes pipelines. If more have the tool switched on, the state is `not_known` unless something is wrong.

## Lineage

Lineage edges identify endpoints by [MRN](../MRNs/index.md), such as `mrn://asset/table/postgresql/analytics.public.orders`. Read the graph from any node; write one edge or many at a time.

### Read the graph

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, LineageApi

lineage = LineageApi(AuthenticatedApiClient.connect())

graph = lineage.get_lineage_assets_id_sync(id=asset_id, direction="both", limit=50)
upstream = lineage.get_lineage_assets_id_sync(id=asset_id, direction="upstream", limit=10)

# Leave out edge types you don't want, e.g. structural CONTAINS edges
flow = lineage.get_lineage_assets_id_sync(id=asset_id, exclude_types="CONTAINS")
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

graph, err := client.Lineage.Get(ctx, assetID, marmot.LineageOptions{
    Direction: "both",
    Limit:     50,
})
if err != nil {
    return err
}

upstream, err := client.Lineage.Upstream(ctx, assetID, marmot.LineageOptions{Limit: 10})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const graph = await client.lineage.get(assetId, {
  direction: "both",
  depth: 3,
});
const upstream = await client.lineage.upstream(assetId, { depth: 2 });
const downstream = await client.lineage.downstream(assetId, { depth: 2 });
```

</TabPanel>

</Tabs>

### Ask what depends on an asset

`GET /api/v1/answers` counts across the graph for you. Ask one of five questions about an asset, by its ID, MRN or name:

| Question | Answers |
|---|---|
| `stops` | What stops working when the asset does |
| `what` | What the asset is part of, needs and is needed by |
| `where_changed` | Where the asset is changed, such as the release that installs it |
| `waits` | What is installed after it |
| `why` | What failed or stopped in its last run on the way to the asset, with when and the source's own error |

```bash
curl -G https://marmot.example.com/api/v1/answers \
  -H "X-API-Key: $MARMOT_API_KEY" \
  -d question=stops -d about=analytics.public.orders
```

A `why` answer that finds nothing wrong says so, and `not_looked_at` names the sources that send no results of their runs. `ids` lists every asset the answer names, with the cause first.

Each list has a `total` of everything found and names the first 20 assets, or up to 500 with `shown`. `not_looked_at` says what the answer leaves out, such as a relation Marmot doesn't know, a source it hasn't read lately or what the source doesn't tell it, like which dashboards watch a service. When several unrelated assets have the name, `about` is empty and the answer lists them so you can ask again with an ID.

### Write edges

Prefer `/lineage/direct` and `/lineage/batch` for new integrations. Each edge is a source and a target named by [MRN](../MRNs/index.md), such as `mrn://asset/table/postgresql/orders`, and both assets must already be in the catalog. Marmot removes duplicate edges.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, LineageApi
from marmot.generated.models import LineageEdge

lineage = LineageApi(AuthenticatedApiClient.connect())

# Single edge
lineage.post_lineage_direct_sync(
    lineage_edge=LineageEdge(
        source="mrn://asset/table/postgresql/orders",
        target="mrn://asset/topic/kafka/orders.events",
    )
)

# Batched: one HTTP call, many edges
lineage.post_lineage_batch_sync(
    lineage_edge=[
        LineageEdge(
            source="mrn://asset/table/postgresql/orders",
            target="mrn://asset/topic/kafka/orders.events",
        ),
        LineageEdge(
            source="mrn://asset/topic/kafka/orders.events",
            target="mrn://asset/bucket/s3/orders-archive",
        ),
    ]
)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

// Single edge
_, err := client.Lineage.Write(ctx, marmot.WriteEdgeInput{
    Source: "mrn://asset/table/postgresql/orders",
    Target: "mrn://asset/topic/kafka/orders.events",
})
if err != nil {
    return err
}

// Batched: one HTTP call, many edges
_, err = client.Lineage.Batch(ctx, []marmot.WriteEdgeInput{
    {
        Source: "mrn://asset/table/postgresql/orders",
        Target: "mrn://asset/topic/kafka/orders.events",
    },
    {
        Source: "mrn://asset/topic/kafka/orders.events",
        Target: "mrn://asset/bucket/s3/orders-archive",
    },
})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

await client.lineage.write({
  source: "mrn://asset/table/postgresql/orders",
  target: "mrn://asset/topic/kafka/orders.events",
});

await client.lineage.batch([
  [
    "mrn://asset/table/postgresql/orders",
    "mrn://asset/topic/kafka/orders.events",
  ],
  [
    "mrn://asset/topic/kafka/orders.events",
    "mrn://asset/bucket/s3/orders-archive",
  ],
]);
```

</TabPanel>

</Tabs>

Leave `Type` empty (`DIRECT` is the default) for code-derived edges; set it explicitly (`"writes"`, `"AGENT_LOOKUP"`, …) when you want to distinguish causes in the lineage graph.

## Glossary

Business glossary terms with definitions, descriptions and hierarchies via `parent_term_id`.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, GlossaryApi
from marmot.generated.models import CreateTermRequest, UpdateTermRequest

glossary = GlossaryApi(AuthenticatedApiClient.connect())

page = glossary.get_glossary_list_sync(limit=50)
print(f"{len(page.terms or [])} of {page.total} terms")

hits = glossary.get_glossary_search_sync(q="customer")

term = glossary.post_glossary_sync(
    create_term_request=CreateTermRequest(
        name="PII",
        definition="Personally Identifiable Information",
        description="Data that can identify an individual.",
    )
)

glossary.put_glossary_id_sync(
    id=term.id,
    update_term_request=UpdateTermRequest(name="Personally Identifiable Information"),
)
glossary.delete_glossary_id_sync(id=term.id)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

page, err := client.Glossary.List(ctx, marmot.GlossaryListOptions{Limit: 50})
if err != nil {
    return err
}
hits, err := client.Glossary.Search(ctx, marmot.GlossarySearchOptions{Query: "customer"})

term, err := client.Glossary.Create(ctx, marmot.CreateTermInput{
    Name:        "PII",
    Definition:  "Personally Identifiable Information",
    Description: "Data that can identify an individual.",
})

_, err = client.Glossary.Update(ctx, term.ID, marmot.UpdateTermInput{
    Name: "Personally Identifiable Information",
})
err = client.Glossary.Delete(ctx, term.ID)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const page = await client.glossary.list({ limit: 50 });
const hits = await client.glossary.search({ query: "customer" });

const term = await client.glossary.create({
  name: "PII",
  definition: "Personally Identifiable Information",
  description: "Data that can identify an individual.",
});

await client.glossary.update(term.id!, {
  name: "Personally Identifiable Information",
});
await client.glossary.delete(term.id!);
```

</TabPanel>

</Tabs>

## Users and teams

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, TeamsApi, UsersApi

client = AuthenticatedApiClient.connect()
users, teams = UsersApi(client), TeamsApi(client)

me = users.get_users_me_sync()
user = users.get_users_id_sync(id=user_id)
page = users.get_users_sync(active=True, limit=100)

all_teams = teams.get_teams_sync()
team = teams.get_teams_id_sync(id=team_id)
members = teams.get_teams_id_members_sync(id=team_id)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

me, err := client.Users.Me(ctx)
if err != nil {
    return err
}
user, err := client.Users.Get(ctx, userID)
active := true
users, err := client.Users.List(ctx, marmot.UsersListOptions{Active: &active, Limit: 100})

teams, err := client.Teams.List(ctx, marmot.TeamsListOptions{})
team, err := client.Teams.Get(ctx, teamID)
members, err := client.Teams.Members(ctx, teamID)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const me = await client.users.me();
const user = await client.users.get(userId);
const users = await client.users.list({ active: true, limit: 100 });

const teams = await client.teams.list();
const team = await client.teams.get(teamId);
const members = await client.teams.members(teamId);
```

</TabPanel>

</Tabs>

## API keys

Manage personal API keys for the authenticated user. The full key token is only readable from the `create` response, so store it immediately.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, UsersApi
from marmot.generated.models import CreateAPIKeyRequest

users = UsersApi(AuthenticatedApiClient.connect())

keys = users.get_users_apikeys_sync()
created = users.post_users_apikeys_sync(
    create_api_key_request=CreateAPIKeyRequest(name="ci-deploy", expires_in_days=30)
)
print(created.key)  # only readable here
users.delete_users_apikeys_id_sync(id=created.id)
```

</TabPanel>

<TabPanel value="go">

```go
import (
    "fmt"

    marmot "github.com/marmotdata/marmot/sdk/go"
)

keys, err := client.APIKeys.List(ctx)
if err != nil {
    return err
}
created, err := client.APIKeys.Create(ctx, marmot.CreateAPIKeyInput{
    Name:          "ci-deploy",
    ExpiresInDays: 30,
})
fmt.Println(created.Key) // only readable here
err = client.APIKeys.Delete(ctx, created.ID)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const keys = await client.apiKeys.list();
const created = await client.apiKeys.create({
  name: "ci-deploy",
  expiresInDays: 30,
});
console.log(created.key); // only readable here
await client.apiKeys.delete(created.id!);
```

</TabPanel>

</Tabs>

## Runs

Read pipeline-ingestion run history. Useful when wiring up alerts on failed ingests or audit dashboards.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, RunsApi

runs = RunsApi(AuthenticatedApiClient.connect())

recent = runs.get_runs_sync(statuses="failed,running", limit=20)
run = runs.get_runs_id_sync(id=run_id)
entities = runs.get_runs_id_entities_sync(id=run_id, status="failed")
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

recent, err := client.Runs.List(ctx, marmot.RunsListOptions{
    Statuses: "failed,running",
    Limit:    20,
})
if err != nil {
    return err
}
run, err := client.Runs.Get(ctx, runID)
entities, err := client.Runs.Entities(ctx, runID, marmot.RunEntitiesOptions{
    Status: "failed",
})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const recent = await client.runs.list({
  statuses: "failed,running",
  limit: 20,
});
const run = await client.runs.get(runId);
const entities = await client.runs.entities(runId, { status: "failed" });
```

</TabPanel>

</Tabs>

## Metrics

Catalog usage and breakdown metrics. `top_assets` and `top_queries` take an inclusive `[start, end]` window of RFC3339 timestamps.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, MetricsApi

metrics = MetricsApi(AuthenticatedApiClient.connect())

total = metrics.get_metrics_assets_total_sync()
print(total.count)

by_type = metrics.get_metrics_assets_by_type_sync()
by_provider = metrics.get_metrics_assets_by_provider_sync()

top = metrics.get_metrics_top_assets_sync(
    start="2025-01-01T00:00:00Z",
    end="2025-02-01T00:00:00Z",
    limit=10,
)
queries = metrics.get_metrics_top_queries_sync(
    start="2025-01-01T00:00:00Z",
    end="2025-02-01T00:00:00Z",
    limit=10,
)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

total, err := client.Metrics.TotalAssets(ctx)
if err != nil {
    return err
}
byType, err := client.Metrics.AssetsByType(ctx)
byProvider, err := client.Metrics.AssetsByProvider(ctx)

top, err := client.Metrics.TopAssets(ctx, marmot.TopOptions{
    Start: "2025-01-01T00:00:00Z",
    End:   "2025-02-01T00:00:00Z",
    Limit: 10,
})
queries, err := client.Metrics.TopQueries(ctx, marmot.TopOptions{
    Start: "2025-01-01T00:00:00Z",
    End:   "2025-02-01T00:00:00Z",
    Limit: 10,
})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const total = await client.metrics.totalAssets();
const byType = await client.metrics.assetsByType();
const byProvider = await client.metrics.assetsByProvider();

const top = await client.metrics.topAssets({
  start: "2025-01-01T00:00:00Z",
  end: "2025-02-01T00:00:00Z",
  limit: 10,
});
const queries = await client.metrics.topQueries({
  start: "2025-01-01T00:00:00Z",
  end: "2025-02-01T00:00:00Z",
  limit: 10,
});
```

</TabPanel>

</Tabs>

## Data queries

The Go client runs read-only SQL against a source as the caller, with the same permission checks as the UI, and lists the sources it may query. In Python and TypeScript, the generated query API covers the same endpoints.

```go
sources, err := c.Query.Sources(ctx, "", 50, 0)

res, err := c.Query.Run(ctx, marmot.QueryRunInput{
    Source:    "warehouse",
    Statement: "select order_id, amount_gbp from orders limit 10",
    MaxRows:   10,
})
for _, row := range res.Rows {
    fmt.Println(row)
}
```

`Run` returns the rows with their columns, the query's ID in **Query audit** and what the catalog says about each table it read. `History` pages through past queries; without `access:view` it only returns your own.

## Plugin versions

`c.Plugins` in the Go client manages the core plugins a self-hosted server runs, as `marmot plugins` does: `Versions` lists them with available updates, `SetVersion` moves one, and `Pin`, `Rollback` and `Reset` control where it stays. See [plugin updates](../Configure/plugin-updates.md).

## Owners

Search the catalog for asset owners (users and teams).

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, OwnersApi

owners = OwnersApi(AuthenticatedApiClient.connect())

hits = owners.get_owners_search_sync(q="alice", limit=10)
for owner in hits.owners or []:
    print(owner)
```

</TabPanel>

<TabPanel value="go">

```go
import marmot "github.com/marmotdata/marmot/sdk/go"

hits, err := client.Owners.Search(ctx, "alice", marmot.OwnerSearchOptions{Limit: 10})
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const hits = await client.owners.search("alice", { limit: 10 });
```

</TabPanel>

</Tabs>

## Admin

Trigger or poll a full search reindex. This needs admin permissions.

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AdminApi, AuthenticatedApiClient

admin = AdminApi(AuthenticatedApiClient.connect())

accepted = admin.post_admin_search_reindex_sync()
status = admin.get_admin_search_reindex_sync()
print(status.running, status.es_configured)
```

</TabPanel>

<TabPanel value="go">

```go
import "fmt"

_, err := client.Admin.Reindex(ctx)
if err != nil {
    return err
}
status, err := client.Admin.ReindexStatus(ctx)
fmt.Println(status.Running, status.EsConfigured)
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect } from "@marmotdata/sdk";

const client = await connect();

const accepted = await client.admin.reindex();
const status = await client.admin.reindexStatus();
console.log(status.running, status.es_configured);
```

</TabPanel>

</Tabs>

## Handle errors

A failed call returns an error whose type follows the HTTP status, such as not found or rate limited. Many errors also carry a `code` that names what went wrong, such as `not_eligible`. The code never changes, while the message is written for people and may. Compare the code, and show or log the message.

This switches on a tool for a pipeline and acts on two of the codes it can be refused with:

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "Go", value: "go", icon: "mdi:language-go" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
from marmot import AuthenticatedApiClient, MarmotError, PipelineToolsApi
from marmot.generated.models import SetPipelineToolsRequest

pipeline_tools = PipelineToolsApi(AuthenticatedApiClient.connect())

try:
    pipeline_tools.set_pipeline_tools_sync(
        pipeline="01HX...",
        set_pipeline_tools_request=SetPipelineToolsRequest(
            tools=["restart_connector"], triggers={}
        ),
    )
except MarmotError as err:
    if err.code == "starting":
        print("Marmot is still loading its plugins, try again shortly")
    elif err.code == "not_eligible":
        print("This pipeline can't have tools")
    else:
        raise
```

</TabPanel>

<TabPanel value="go">

```go
import (
    "fmt"

    marmot "github.com/marmotdata/marmot/sdk/go"
)

_, err := client.PipelineTools.Set(ctx, "01HX...", []string{"restart_connector"}, nil)
switch marmot.ErrorCode(err) {
case "starting":
    fmt.Println("Marmot is still loading its plugins, try again shortly")
case "not_eligible":
    fmt.Println("This pipeline can't have tools:", err)
default:
    return err
}
```

</TabPanel>

<TabPanel value="ts">

```ts
import { connect, MarmotError } from "@marmotdata/sdk";

const client = await connect();

try {
  await client.pipelineTools.set("01HX...", { tools: ["restart_connector"] });
} catch (err) {
  if (!(err instanceof MarmotError)) throw err;
  if (err.code === "starting") {
    console.log("Marmot is still loading its plugins, try again shortly");
  } else if (err.code === "not_eligible") {
    console.log("This pipeline can't have tools:", err.message);
  } else {
    throw err;
  }
}
```

</TabPanel>

</Tabs>

An error without a code leaves it empty: `None` in Python, `""` in Go and `undefined` in TypeScript. Handle those by their type or HTTP status.

## Next steps

- [Marmot for agents](../Agents/index.md): give LLM agents the catalog as tools and record their lineage.
- [REST API](/api): every endpoint the SDKs wrap, with its request and response.
