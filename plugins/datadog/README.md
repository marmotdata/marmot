The Datadog plugin catalogues a Datadog organization's Software Catalog, teams, monitors, SLOs, dashboards and notebooks, so the services behind a system and what watches them sit next to it in the catalogue. Catalog dependencies become lineage, including the ones Datadog found in traces, and each monitor and SLO hangs under the service it watches.

| Asset | MRN | Lineage |
|---|---|---|
| Service, Datastore, Queue, System, API | `mrn://asset/<kind>/datadog/<namespace>.<name>` | `DEPENDS_ON` from each entity it depends on; `CONTAINS` from the system it is part of |
| Team | `mrn://asset/team/datadog/<team-id>` | `CONTAINS` each entity the team owns or co-owns |
| Monitor | `mrn://asset/monitor/datadog/<monitor-id>` | `DEPENDS_ON` from the service each `service:` tag names |
| SLO | `mrn://asset/slo/datadog/<slo-id>` | `DEPENDS_ON` from its service and from the monitors it is built on |
| Dashboard | `mrn://asset/dashboard/datadog/<dashboard-id>` | |
| Notebook | `mrn://asset/notebook/datadog/<notebook-id>` | |

Software Catalog entities are named by kind, namespace and name, as Datadog references them, so the `service:` tag on a monitor finds its service. A tag naming a service that two namespaces share is ambiguous and links nothing. A dependency is sent only when both ends are in the run, so an entity outside the catalogue never becomes a dangling edge. Custom entity kinds are left out.

An entity's owner and additional owners become its owners, by team name. Metadata holds what stays put between runs: a monitor's state, an SLO's status and error budget and a team's member count change all the time, so they are left out. A monitor's notification message is not read during discovery, and notebook cells are never read.

## Signing in

On a Marmot that offers a Datadog connection, select **Connect to Datadog**: you sign in to Datadog with OAuth and Marmot gives the plugin a fresh access token before each run. A Marmot without such a connection does not show the option.

Otherwise, create an API key and an application key under **Organization Settings** in Datadog and set them as `api_key` and `application_key`. Scope the application key to read access for the Software Catalog, teams, monitors, SLOs, dashboards and notebooks; tools also need access to manage downtimes and to post events. Set `site` to the site you sign in at, such as `datadoghq.eu`.

## Configuration

```yaml
site: "datadoghq.com"
api_key: "${DD_API_KEY}"
application_key: "${DD_APP_KEY}"
include_notebooks: true
tags:
  - "datadog"
```

| Setting | Default | What it does |
|---|---|---|
| `site` | `datadoghq.com` | One of `datadoghq.com`, `us3.datadoghq.com`, `us5.datadoghq.com`, `datadoghq.eu`, `ap1.datadoghq.com`, `ap2.datadoghq.com` or `ddog-gov.com` |
| `api_key`, `application_key` | | The keys to sign in with, asked for only without a connection |
| `include_catalog` | `true` | Catalogue Software Catalog services, datastores, queues, systems and APIs |
| `include_discovered` | `true` | Include services and dependencies Datadog found in traces, not only those with a definition |
| `include_dependencies` | `true` | Read Software Catalog relations as lineage |
| `include_teams` | `true` | Catalogue teams |
| `include_monitors` | `true` | Catalogue monitors |
| `include_slos` | `true` | Catalogue SLOs |
| `include_dashboards` | `true` | Catalogue dashboards |
| `include_notebooks` | `true` | Catalogue notebooks |
| `tools.services` | | Services, as in their `service:` tag, whose monitors tools may change; empty allows no changes |

## Removal and failures

An entity, monitor or other object that Datadog stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as a list the application key may not read. A denied read therefore never wipes metadata or reads as a removal; turn off the include for anything the key should not read.

Lists are read 100 at a time. A rate-limited read is retried after Datadog's `X-RateLimit-Reset`, up to a minute.

## Tools

Tools run only in a runner that allows them. Reads need nothing beyond the credentials. Every change needs the service in `tools.services`: a monitor is in scope when one of its `service:` tags names an allowed service.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `get_monitor` | Nothing: a monitor with its current state and the state of up to 100 groups | Read | |
| `list_service_events` | Nothing: a service's events over the last 1 to 168 hours, up to 100 | Read | |
| `get_slo_status` | Nothing: an SLO's targets, current level and remaining error budget | Read | |
| `mute_monitor` | Mutes a monitor with a downtime of 5 to 720 minutes | Bounded | `unmute_monitor` |
| `unmute_monitor` | Cancels a mute the plugin set | Bounded | `mute_monitor` |
| `schedule_service_downtime` | Starts a downtime of 5 to 720 minutes over every monitor tagged with the service | Bounded | `cancel_service_downtime` |
| `cancel_service_downtime` | Cancels a service downtime the plugin scheduled | Bounded | `schedule_service_downtime` |
| `post_service_event` | Posts an event tagged with the service | Costly, irreversible | |

Each change is planned first. Execution reads the target again and refuses when it changed since the plan, such as a downtime someone else added to the monitor in between. Downtime messages and events carry a line naming the task run, and the unmute and cancel tools refuse downtimes without it, so tools never end a downtime a person set. Reasons, titles and event text may not contain `@`, which would notify people. Monitor names, queries, messages and event text come back marked untrusted, because people and other tools write them.

## Trigger

The `monitor_alert` trigger watches the services its policy names. It fires when a monitor tagged with one of them enters Alert or Warn, once per change of state, including monitors already alerting when the watch starts. Each event names the monitor and its service, and carries the monitor's name only as untrusted detail.
