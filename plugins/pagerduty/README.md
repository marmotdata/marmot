The PagerDuty plugin catalogues a PagerDuty account's services, business services, teams, escalation policies, schedules and integrations, so the on-call setup behind a system sits next to it in the catalog. Service dependencies become lineage between services and business services, each integration feeds its service, and a team contains its services, policies and schedules. A service's teams become its owners.

## Required permissions

Create a REST API key under **Integrations > API Access Keys** in PagerDuty. A read-only key is enough to catalog the account; tools that change incidents and maintenance windows need a key with write access, and an acting user's email address, because PagerDuty records each change against a user.

Everyone who can view assets in Marmot sees what the plugin catalogues. An account's REST API key isn't tied to what one person may see, so the plugin leaves out private teams and the services, escalation policies, schedules and business services that belong only to them. What also belongs to a public team stays, without the private team's name. If a key is left seeing nothing but private teams, the integrations of the services Marmot had stay with their names until a run finds something to catalog. If there are private teams and you turn schedules or escalation policies off, nothing names one of those any more. It reads the list of teams for this even with teams turned off, and each team once more if the list doesn't say which are private. A team whose own record doesn't say either counts as public, which is PagerDuty's default. If PagerDuty says it for no team at all, nothing is left out and the run logs a warning.

The tools do the same: an incident on a private team's service is answered for as if it weren't there, unless you name the service in `tools.services`. An escalation policy that belongs only to private teams isn't named. To tell, a read of any other service's incidents reads the service, the escalation policy and the list of teams too. A trigger watches the services its own settings name.

## Naming

Assets are named by their PagerDuty IDs, so renaming a service in PagerDuty renames the asset and keeps everything people added to it. A dependency is sent only when both services are in the run, so a service outside the key's view never becomes a dangling edge.

## What is read

A service's status, its last incident time and who is on call now change with every incident and shift, so they are left out. Schedules carry their members. An integration's key and email address let anyone open incidents, so the plugin never reads them.

## Limits

Business services and dependencies need a PagerDuty plan that includes them; turn them off on a plan that does not. Any read that fails fails the whole run, so a denied read never wipes metadata or reads as a removal. PagerDuty pages lists 100 at a time and reads no further than 10,000 objects of one kind, so a longer list fails the run. A rate-limited read is retried after PagerDuty's `ratelimit-reset`, up to a minute.
