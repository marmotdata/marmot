The Hightouch plugin reads the Hightouch REST API and catalogues a workspace's sources, models, destinations, each sync as a Pipeline and the objects syncs write in each destination. It links them into lineage from the warehouse to the business tools Hightouch sends data to:

- Source CONTAINS Model, for each model built on the source.
- Table FEEDS Model, for a model built on a warehouse table.
- dbt model FEEDS Model, for a model built on a dbt model.
- Model FEEDS Pipeline, for each sync of the model.
- Destination CONTAINS Object, and Pipeline PRODUCES Object, for each object a sync writes, such as a Salesforce `Contact`.
- Model DEPENDS_ON Object, with column lineage from each model column to the destination field a sync maps it to, run by the sync.

A sync whose configuration names no object, such as an audience sent to an ad platform, PRODUCES its destination. Models written in SQL get no lineage from the tables they query: the plugin keeps the SQL in the model's `sql` metadata but does not parse it.

## MRNs

| Asset | MRN |
|---|---|
| Source | `mrn://asset/source/hightouch/<source-id>` |
| Model | `mrn://asset/model/hightouch/<model-id>` |
| Destination | `mrn://asset/destination/hightouch/<destination-id>` |
| Sync | `mrn://asset/pipeline/hightouch/<sync-id>` |
| Destination object | `mrn://asset/object/hightouch/<destination-id>.<object>` |

Warehouse tables get the identity their own plugin gives them, so a table this plugin links to and the warehouse's plugin catalogues is one asset. Hightouch writes a table model's table as `table`, `schema.table` or `database.schema.table`; the missing levels come from the source's database and schema.

| Source type | Table MRN |
|---|---|
| `snowflake` | Snowflake `<database>.<schema>.<table>`, schema `PUBLIC` when the name has none |
| `bigquery` | BigQuery `<project>.<dataset>.<table>` |
| `databricks` | Unity Catalog `<catalog>.<schema>.<table>`, schema `default` when the name has none |
| `redshift` | Redshift `<database>.<schema>.<table>`, schema `public` when the name has none |
| `postgres` | PostgreSQL `<database>.<schema>.<table>`, schema `public` when the name has none |
| `mysql` | MySQL `<database>.<table>` |

Table models on other sources are catalogued without upstream lineage.

A model built on a dbt model links to the dbt plugin's model, `mrn://asset/model/dbt/<database>.<schema>.<name>`. Set `dbt_zone` to the zone of the dbt pipeline when it has one. dbt Cloud models carry no database or schema, so they get no dbt lineage.

## Zones

Tables in a warehouse reached by host, Redshift, PostgreSQL and MySQL, carry the host and port from the source's configuration as a hint, and Marmot picks the zone that owns that address. When that is not enough, or for Snowflake, BigQuery and Databricks, name the zone for a source's tables in `source_zones`, by source ID, slug or name:

```yaml
source_zones:
  warehouse: snowflake-prod
dbt_zone: dbt-prod
```

## Signing in

Create a workspace API key in Hightouch under **Settings**, **API keys**, and set it as `api_key`. Discovery and the read tools need a user group that can view sources, models, destinations and syncs. The write tools need one that can manage the syncs they change. Hightouch's API takes only workspace API keys, with no OAuth sign-in, so the plugin has no sign-in with Marmot's identity or a connection.

## What is read

Every list (sources, models, destinations and syncs) is read in full before anything is sent, and a list that fails fails the run, so a denied read never empties what the catalog holds. From a source's configuration the plugin keeps only the host, account, project, catalog, database and schema; nothing else, including any credential, is read into the catalog. A sync's status and last run time change with every run, so they are left out of metadata: the tools and the trigger report them.

Destination objects carry the fields syncs write as columns, with type `unknown` because Hightouch does not report destination field types. Static and template mappings copy no model column, so they are left out.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_sync_status` | Read | Returns the sync's status, whether it is disabled, its last run time and schedule, and one run's status, row counts and error when `run_id` is given |
| `list_sync_runs` | Read | Returns the sync's most recent runs, newest first, from the last week by default |
| `trigger_sync` | Bounded, self-healing | Starts a run that sends the rows that changed since the last run; refused while the sync is disabled or a run is in progress |
| `trigger_full_resync` | Costly, irreversible | Starts a run that sends every row of the model again; refused unless `tools.allow_full_resync` is set |
| `disable_sync` | Bounded, reversible | Disables the sync so its schedule starts no runs; undone by `enable_sync` |
| `enable_sync` | Bounded, reversible | Enables a disabled sync; undone by `disable_sync` |

Writes reach only the syncs listed by ID in the runner's `tools.syncs`; with none listed, every write is refused and the reads still work. Each write is planned first, and runs only while the sync still looks as it did in the plan. Hightouch attributes API changes to the user who created the key, so the task run and the person behind each write are also written to the plugin's log.

```yaml
tools:
  syncs: ["30", "31"]
  allow_full_resync: false
```

## Triggers

`sync_failing` polls Hightouch, every five minutes by default, and fires once for each run that left a sync `failed`, `warning` (finished with rows the destination rejected) or `interrupted`. A later bad run fires again, and a successful run clears it. The event names the sync and carries the last run's error as untrusted detail.

## Limits

Hightouch accepts 200 requests per 10 seconds per workspace. A rate-limited request is retried after Hightouch's `Retry-After`, up to a minute; a longer wait fails the run.
