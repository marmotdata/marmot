The Census plugin reads the Census Activations management API (version 2) and catalogues a workspace's sources, datasets, segments, destinations, each sync as a Pipeline and the objects syncs write in each destination. It links them into lineage from the warehouse to the business tools Census sends data to:

- Source CONTAINS Model, for each dataset on the source, and Source CONTAINS Segment, for each segment.
- Model FEEDS Segment, for the dataset a segment filters.
- Table FEEDS Pipeline, for a sync that reads a warehouse table.
- Model FEEDS Pipeline, for a sync that reads a dataset or a model, and Segment FEEDS Pipeline, for a sync that reads a segment or one of its cohorts.
- Destination CONTAINS Object, and Pipeline PRODUCES Object, for each object a sync writes, such as a Salesforce `Contact`.
- Table, Model or Segment DEPENDS_ON Object, with column lineage from each source column to the destination field a sync maps it to, run by the sync.

A sync whose configuration names no object PRODUCES its destination. Datasets written in SQL get no lineage from the tables they query: the plugin keeps the SQL in the dataset's `sql` metadata but does not parse it.

Census calls a destination paired with a source an activation, and the API names destinations by activation ID. Datasets are Census's models; the plugin catalogues them as Model assets with their columns and types. A sync that reads a model Census lists no dataset for, such as one built on a dbt model, carries that dataset in the sync itself, and the plugin catalogues it from there with `query_type` `dbt` and its compiled SQL. Census does not say which dbt model such a dataset is built on, so it gets no link to the dbt plugin's model; sync from the table the dbt model builds to get table lineage instead.

## MRNs

| Asset | MRN |
|---|---|
| Source | `mrn://asset/source/census/<source-id>` |
| Dataset | `mrn://asset/model/census/<dataset-id>` |
| Segment | `mrn://asset/segment/census/<segment-id>` |
| Destination | `mrn://asset/destination/census/<activation-id>` |
| Sync | `mrn://asset/pipeline/census/<sync-id>` |
| Destination object | `mrn://asset/object/census/<activation-id>.<object>` |

Warehouse tables get the identity their own plugin gives them, so a table this plugin links to and the warehouse's plugin catalogues is one asset. Census names a sync's table by catalog, schema and name; an empty catalog comes from the source's connection.

| Source type | Table MRN |
|---|---|
| `snowflake` | Snowflake `<database>.<schema>.<table>` |
| `bigquery`, `big_query` | BigQuery `<project>.<dataset>.<table>` |
| `databricks` | Unity Catalog `<catalog>.<schema>.<table>` |
| `redshift` | Redshift `<database>.<schema>.<table>` |
| `postgres` | PostgreSQL `<database>.<schema>.<table>` |
| `mysql` | MySQL `<database>.<table>`, where Census's schema is the database |

Table syncs on other sources are catalogued without upstream lineage.

## Zones

Tables in a warehouse reached by host, Redshift, PostgreSQL and MySQL, carry the host and port from the source's connection as a hint, and Marmot picks the zone that owns that address. When that is not enough, or for Snowflake, BigQuery and Databricks, name the zone for a source's tables in `source_zones`, by source ID or name:

```yaml
source_zones:
  warehouse: snowflake-prod
```

## Signing in

Create a personal access token for the Activations API under your user settings in Census, and set it as `access_token`. Set `region: eu` when your organisation is in Census's EU region. The token has the permissions of the user who created it: discovery and the read tools need a user who can view sources, datasets, segments, destinations and syncs, and the write tools one who can edit the syncs they change. Census offers no OAuth sign-in to third-party apps, only to its own partners, so the plugin has no sign-in with Marmot's identity or a connection.

## What is read

Every list (sources, datasets, each source's segments, activations and syncs) is read in full before anything is sent, and a list that fails fails the run, so a denied read never empties what the catalog holds. If your plan has no segments, set `include_segments: false`. From a source's connection the plugin keeps only the host, account, project, catalog and database; nothing else, including any credential, is read into the catalog. A sync's status and a segment's record count change with every run, so they are left out of metadata: the tools and the trigger report a sync's runs.

Destination objects carry the fields syncs write as columns, with type `unknown` because Census does not report destination field types with a sync. Constant and Liquid template mappings copy no source column, so they are left out.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_sync_status` | Read | Returns the sync's status, whether it is paused, its schedule and its latest run, or one run's status, record counts and error when `run_id` is given |
| `list_sync_runs` | Read | Returns the sync's most recent runs, newest first, from the last week by default |
| `trigger_sync` | Bounded, self-healing | Starts a run that sends the records that changed since the last run; refused while the sync is paused or a run is in progress |
| `trigger_full_resync` | Costly, irreversible | Starts a full sync that sends every record of the sync's source again; refused unless `tools.allow_full_resync` is set, and for append syncs |
| `pause_sync` | Bounded, reversible | Pauses the sync so its schedule and triggers start no runs; undone by `unpause_sync` |
| `unpause_sync` | Bounded, reversible | Unpauses a paused sync; undone by `pause_sync` |

Writes reach only the syncs listed by ID in the runner's `tools.syncs`; with none listed, every write is refused and the reads still work. Each write is planned first, and runs only while the sync and its latest run still look as they did in the plan. Census attributes API changes to the user who created the token, so the task run and the person behind each write are also written to the plugin's log.

```yaml
tools:
  syncs: ["30", "31"]
  allow_full_resync: false
```

## Triggers

`sync_failing` polls Census, every five minutes by default, and fires once for each failed run of a sync whose status is `failing`. A later failed run fires again, and a sync that recovers clears it. The event names the sync and the run, and carries the run's error as untrusted detail.

## Limits

A rate-limited request is retried after Census's `Retry-After`, up to a minute; a longer wait fails the run. Census serves at most 100 items per page, so `page_size` is at most 100.
