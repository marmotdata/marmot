The Keycloak plugin catalogues the realms, groups, clients and roles of a Keycloak server through its Admin REST API. A realm contains its top-level groups, its clients and its realm roles, a group contains its sub-groups and a client contains its client roles. Lineage follows the way access flows, from who holds it to what it gives. A group has lineage to each role assigned to it, and a composite role to each role it includes. Everything downstream of a group is what its members can do.

## Supported versions

Keycloak 23 or later, which lists sub-groups separately from their parents.

## People data

Users are never catalogued as assets. With `include_members` on, each group lists its enabled direct members by display name and email only, up to `max_members`. No other user attribute is read into the catalog: no phone numbers, addresses or custom attributes. Groups record the names of their attributes but never the values. Clients are read without their secrets, and realms without their keys, mail server settings or identity provider settings.

## Before you start

Sign in with a service account (recommended) or an admin's username and password.

For a service account, create an OpenID Connect client in the sign-in realm with **Client authentication** and **Service account roles** on. On its **Service account roles** tab, assign these roles of the `realm-management` client:

| Role | Needed for |
|---|---|
| `view-realm`, `view-users`, `view-clients` | realms, groups, members, clients and roles |
| `view-identity-providers` | identity provider aliases, unless `include_identity_providers` is off |
| `manage-users` | adding and removing group members |
| `view-events` | the trigger for people added to watched groups |

On Keycloak versions that have the `kc-admin-api` client scope, add it to the client on its **Client scopes** tab, as Default or Optional. Without it Keycloak refuses Admin REST API calls with 401.

To catalogue other realms than the sign-in realm, create the client in `master` and give its service account the matching roles of each realm's `<realm>-realm` client.

The trigger reads admin events, so turn on **Save events** under **Realm settings**, **Events**, **Admin events settings** in each realm it watches. It refuses to start on a realm that does not save them.

## Naming

Realms, groups, clients and roles are named by their Keycloak IDs, for example `mrn://asset/group/keycloak/3f0c2d4e-9b1a-4c3e-8f5d-2a7b6c1d0e9f`, so renaming one keeps everything people added to it.

A group's name is the form Keycloak sends in the groups claim at sign-in. By default that is its full path, such as `/engineering/data`, which the group membership mapper sends while **Full group path** is on. Set `group_name` to `name` when the mapper has it off; both forms are recorded either way. When Keycloak is also Marmot's single sign-on provider, map that group to a team in the single sign-on settings. Its members then join the team as they sign in, so the catalogued group and the team that owns assets share one name.
