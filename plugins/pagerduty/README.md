The PagerDuty plugin catalogues a PagerDuty account's services, business services, teams, escalation policies, schedules and integrations, so the on-call setup behind a system sits next to it in the catalogue. Service dependencies become lineage, and a team's services, policies and schedules hang under it.

| Asset | MRN | Lineage |
|---|---|---|
| Service | `mrn://asset/service/pagerduty/<service-id>` | `DEPENDS_ON` from each service it depends on |
| Business service | `mrn://asset/business-service/pagerduty/<business-service-id>` | `DEPENDS_ON` from each service that supports it |
| Team | `mrn://asset/team/pagerduty/<team-id>` | `CONTAINS` each service, business service, escalation policy and schedule of the team |
| Escalation policy | `mrn://asset/escalation-policy/pagerduty/<policy-id>` | |
| Schedule | `mrn://asset/schedule/pagerduty/<schedule-id>` | |
| Integration | `mrn://asset/integration/pagerduty/<service-id>.<integration-id>` | `FEEDS` its service |

Assets are named by their PagerDuty IDs, so renaming a service in PagerDuty renames the asset and keeps everything people added to it. A service's teams become its owners. A dependency is sent only when both services are in the run, so a service outside the account's view never becomes a dangling edge.

Metadata holds what stays put between runs. A service's status, its last incident time and who is on call now change with every incident and shift, so they are left out. An integration's key and email address let anyone open incidents, so the plugin never reads them.

## Signing in

On a Marmot with a PagerDuty connection, select **Connect to PagerDuty**.

Otherwise, create a REST API key under **Integrations > API Access Keys** in PagerDuty and set it as `token`. A read-only key is enough to catalogue the account. Set `region` to `eu` for an account hosted in the EU service region.

## Configuration

```yaml
token: "${PAGERDUTY_API_KEY}"
region: "us"
include_schedules: true
tags:
  - "pagerduty"
```

| Setting | Default | What it does |
|---|---|---|
| `token` | | REST API key, asked for only without a connection |
| `region` | `us` | `us` for api.pagerduty.com, `eu` for api.eu.pagerduty.com |
| `include_business_services` | `true` | Catalogue business services |
| `include_teams` | `true` | Catalogue teams |
| `include_escalation_policies` | `true` | Catalogue escalation policies |
| `include_schedules` | `true` | Catalogue schedules, with their members but without the current on-call |
| `include_integrations` | `true` | Catalogue each service's integrations |
| `include_dependencies` | `true` | Read service dependencies, one request per service and business service |
| `tools.services` | | IDs of the services tools may change; empty allows no changes |
| `tools.from_email` | | Email address of the PagerDuty user that changes are made as |

## Removal and failures

A service, team or other object that PagerDuty stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as a list the key may not read or a service's dependencies. A denied read therefore never wipes metadata or reads as a removal. Business services and dependencies need a PagerDuty plan that includes them; turn the setting off on a plan that does not.

PagerDuty pages lists 100 at a time and reads no further than 10,000 objects of one kind; a longer list fails the run. A rate-limited read is retried after PagerDuty's `ratelimit-reset`, up to a minute.

## Tools

Tools run only in a runner that allows them. Reads need nothing beyond the key. Every change needs the service in `tools.services` and an acting user in `tools.from_email`, because PagerDuty records each change against a user.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `list_open_incidents` | Nothing: the triggered and acknowledged incidents of a service | Read | |
| `get_incident` | Nothing: one incident with its timeline and notes | Read | |
| `acknowledge_incident` | Acknowledges a triggered incident | Costly, irreversible | |
| `resolve_incident` | Resolves an open incident | Costly, irreversible | |
| `add_incident_note` | Adds a note naming the task run | Bounded | `delete_incident_note` |
| `delete_incident_note` | Deletes a note the plugin added | Bounded | `add_incident_note` |
| `create_incident` | Opens an incident under an incident key; while one with that key is open, nothing changes | Costly, irreversible | |
| `start_maintenance_window` | Puts a service into maintenance for 5 to 240 minutes | Bounded | `end_maintenance_window` |
| `end_maintenance_window` | Ends an ongoing window on one service | Bounded | `start_maintenance_window` |

Each change is planned first. Execution reads the target again and refuses when it changed since the plan, such as an incident someone acknowledged in between. Titles, timelines and notes come back marked untrusted, because people and monitoring tools write them.

## Trigger

The `incident_open` trigger watches the services its policy names. It fires once per incident that has stayed triggered for `for_minutes`, and once per escalation of an open incident, read from the account's log from when the watch starts. Each event names the incident and its service, and carries the title only as untrusted detail.
