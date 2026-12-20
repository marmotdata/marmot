The ServiceNow plugin catalogues the CMDB of a ServiceNow instance: business applications, application services, service offerings, database instances and the databases they hold, servers and clusters. CMDB relationships become lineage, assignment groups become owners and published knowledge articles become documents, so the services and runbooks behind a system sit next to its data in the catalog.

| Asset | MRN | Lineage |
|---|---|---|
| Business application | `mrn://asset/business-application/servicenow/<sys_id>` | `DEPENDS_ON` from each CI it depends on |
| Application service | `mrn://asset/application-service/servicenow/<sys_id>` | `CONTAINS` its service offerings |
| Service offering | `mrn://asset/service-offering/servicenow/<sys_id>` | |
| Database instance | `mrn://asset/database-instance/servicenow/<sys_id>` | `CONTAINS` the databases it holds |
| Database catalog | `mrn://asset/database-catalog/servicenow/<sys_id>` | `DEPENDS_ON` from the database another pipeline catalogs |
| Server | `mrn://asset/server/servicenow/<sys_id>` | `CONTAINS` what runs on it |
| Cluster | `mrn://asset/cluster/servicenow/<sys_id>` | `CONTAINS` its members |
| Document | `mrn://asset/document/servicenow/<sys_id>` | |

Assets are named by sys_id, so renaming a CI in ServiceNow renames the asset and keeps everything people added to it. A CI's support group and managing group become its owners. A database CI whose class is a catalog, such as `cmdb_ci_db_mssql_database`, is a database catalog whichever table returns it.

## Relationships

Each CMDB relationship type maps to one edge. Types not listed are not sent, and a relationship is sent only when both CIs are in the run.

| Relationship type | Edge |
|---|---|
| Depends on::Used by, Uses::Used by, Connects to::Connected by | `DEPENDS_ON` from the child to the parent |
| Runs on::Runs, Hosted on::Hosts | `CONTAINS` from the child (the host) to the parent |
| Contains::Contained by, Members::Member of | `CONTAINS` from the parent to the child |
| Sends data to::Receives data from | `FEEDS` from the parent to the child |

A service offering also hangs under the service it offers.

## Database lineage

A database catalog CI is linked to the database another Marmot pipeline catalogs when exactly one database instance contains it and that instance has an FQDN or an IP address. The link uses the database's name and the instance's host and port, which Marmot resolves to the pipeline that reads that server.

| Catalog class | Instance class | Linked to |
|---|---|---|
| `cmdb_ci_postgresql_schema` | `cmdb_ci_db_postgresql_instance` | PostgreSQL database, port 5432 by default |
| `cmdb_ci_db_mysql_catalog` | `cmdb_ci_db_mysql_instance` | MySQL database, port 3306 by default |
| `cmdb_ci_db_mssql_database` | `cmdb_ci_db_mssql_instance` | SQL Server database, port 1433 by default |

Oracle catalogs are not linked, because the Oracle plugin names schemas under a service name the CMDB does not record. Snowflake is not linked either, because no CMDB class names a Snowflake database with its account. Turn database lineage off with `include_database_lineage: false`.

## Knowledge articles

Only published, active articles are read. Each document is named by its title and described by the first 500 bytes of its body as plain text, with its knowledge base, category and CI as metadata. Set `knowledge_bases` to read only some knowledge bases.

## Signing in

Create an integration user with read access to the CMDB tables, `cmdb_rel_ci` and `kb_knowledge`, such as the `cmdb_read` and `knowledge` roles, and set `username` and `password`. Tools need write access to `incident` as well, such as the `itil` role.

To sign in with an OAuth client instead, register an OAuth application in the instance with the client credentials grant, bound to the integration user, and set `client_id` and `client_secret`.

Marmot has no **Connect to ServiceNow** button. ServiceNow's sign-in flow runs on each customer's own instance, through an application an admin registers there, and Marmot's one-select connections need sign-in addresses that are the same for every customer.

## Configuration

```yaml
instance_url: "https://example.service-now.com"
username: "marmot.integration"
password: "${SERVICENOW_PASSWORD}"
ci_query: "operational_status=1"
tags:
  - "servicenow"
```

| Setting | Default | What it does |
|---|---|---|
| `instance_url` | | HTTPS address of the instance |
| `username`, `password` | | Basic authentication |
| `client_id`, `client_secret` | | An OAuth client, in place of a username and password |
| `include_business_applications` | `true` | Catalog `cmdb_ci_business_app` |
| `include_application_services` | `true` | Catalog `cmdb_ci_service_auto` and the classes under it |
| `include_service_offerings` | `true` | Catalog `service_offering` |
| `include_databases` | `true` | Catalog `cmdb_ci_db_instance` and `cmdb_ci_db_catalog` |
| `include_servers` | `true` | Catalog `cmdb_ci_server` |
| `include_clusters` | `true` | Catalog `cmdb_ci_cluster` |
| `include_relationships` | `true` | Read `cmdb_rel_ci` for the catalogued CIs, 100 CIs per request |
| `include_database_lineage` | `true` | Link database catalogs to databases other pipelines catalog |
| `include_retired` | `false` | Also catalog CIs whose install status is Retired |
| `include_knowledge` | `true` | Catalog published knowledge articles |
| `knowledge_bases` | | sys_ids of the knowledge bases to read; empty reads all |
| `ci_query` | | Encoded query added to every CI read |
| `tools.cis` | | sys_ids of the CIs and services whose incidents tools may change or open; empty allows no changes |
| `tools.assignment_groups` | | sys_ids of the groups tools may assign incidents to |

## Removal and failures

A CI or article that ServiceNow stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as a table the user may not read. A denied read therefore never wipes metadata or reads as a removal. A rate-limited read is retried after ServiceNow's `Retry-After`, up to a minute. Metadata holds what stays put between runs, so operational status and incident counts are left out.

## Tools

Tools run only in a runner that allows them. Reads need nothing beyond read access. Every change needs the incident's CI or service in `tools.cis`, and assigning needs the group in `tools.assignment_groups`.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `list_open_incidents` | Nothing: the active incidents of a CI or service | Read | |
| `get_incident` | Nothing: one incident with its description, resolution and recent work notes | Read | |
| `list_change_requests` | Nothing: change requests whose CI or affected CIs include a CI | Read | |
| `add_work_note` | Adds a work note naming the task run | Costly, irreversible | |
| `create_incident` | Opens an incident under a correlation ID; while one with that ID is active, nothing changes | Costly, irreversible | |
| `assign_incident` | Gives an open incident to an assignment group | Bounded | `assign_incident` with the previous group |
| `resolve_incident` | Resolves an open incident with a resolution code and notes | Costly, irreversible | |

Each change is planned first. Execution reads the incident again and refuses when its `sys_mod_count` or `sys_updated_on` changed since the plan. People appear in tool output by display name only. Short descriptions, descriptions and notes come back marked untrusted, because people and monitoring tools write them. The resolution codes are those of a base instance's incident close code list.

## Trigger

The `incident_opened` trigger watches the CIs and services its policy names. It fires once per active incident at one of the watched priorities, 1 and 2 by default, and again if the incident's priority rises. It reads incidents updated since the previous poll, so incidents already at that priority when the watch starts do not fire. Each event names the incident, its CI and its assignment group, and carries the short description only as untrusted detail.
