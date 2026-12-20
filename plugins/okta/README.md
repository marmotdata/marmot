The Okta plugin catalogues the groups and applications of an Okta Workforce Identity org, the org structure behind ownership. Each group carries the active group rules that assign people to it, and an application has lineage from every catalogued group assigned to it. A group rule that names a source group by ID, or exactly by name, draws lineage from that group to the rule's target groups; rules that match names by prefix, substring or pattern draw none.

## People data

Users are never catalogued as assets. With `include_members` on, each group lists its members by display name and work email only, up to `max_members`, leaving out deprovisioned and suspended users. No other profile attribute is read into the catalogue: no phone numbers, addresses, titles, managers, employee numbers or custom attributes. Applications are read without their credentials, sign-on settings or user assignments.

## Before you start

Sign in with an API service app (recommended) or an API token.

For a service app, create an **API Services** app integration in the Admin Console, choose **Public key / Private key** client authentication and add your public key. On the app's **Okta API Scopes** tab grant the scopes the pipeline uses:

| Scope | Needed for |
|---|---|
| `okta.groups.read` | groups, group rules and members |
| `okta.apps.read` | applications and their group assignments |
| `okta.users.read` | members and the group membership tools |
| `okta.groups.manage` | adding and removing group members |
| `okta.logs.read` | the trigger for people added to watched groups |

Then give the app an admin role: **Read-only Administrator** is enough to catalogue the org, and changing members needs a **Group Administrator** role scoped to the groups tools may change.

An API token acts with the permissions of the admin who created it, so create it as a read-only administrator unless tools change members.

## Naming

Groups and applications are named by their Okta IDs, for example `mrn://asset/group/okta/00g1emakyztwryyrrtsk`, so renaming one keeps everything people added to it.

A group's name is the name Okta sends in the `groups` claim at sign-in. When Okta is also Marmot's single sign-on provider, map that group to a team in the single sign-on settings and its members join the team as they sign in, so the catalogued group and the team that owns assets share one name.
