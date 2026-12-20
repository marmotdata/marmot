# keycloak

A real Keycloak 26.8.3 in `start-dev` mode with H2 storage inside the container, started with `--import-realm` so
it imports `fixture/acme-realm.json` before it reports ready. Every object in the realm carries a fixed ID, so the
MRNs in `expected.json` are the same on every run. The container uses about 740 MB with a 320 MB heap.

| Object | Fixture |
|---|---|
| Realm `acme` | display name, session lengths, admin events on, an SMTP password, an enabled and a disabled OIDC identity provider with client secrets |
| Groups | `/engineering` (attributes, realm role data-reader) with `/engineering/data` (realm role data-writer, client role orders-admin) and its `/engineering/data/oncall`, `/engineering/platform` (built-in offline_access); `/finance` (client role orders-reader); `/contractors` |
| Roles | realm roles data-reader and composite data-writer; orders-api client roles orders-reader and composite orders-admin |
| Clients | orders-api (confidential, with a secret), orders-web (public), legacy-portal (disabled, with a secret), marmot and marmot-tools (service accounts) |
| Users | Ada and Grace with phone numbers and other attributes, disabled Bob, Linus in no group |

The plugin signs in as `marmot`, whose service account holds realm-management `view-realm`, `view-users`,
`view-clients` and `view-identity-providers`, with `kc-admin-api` as an optional client scope it asks for.
`marmot-tools` adds `manage-users` and `view-events` for `plugins/keycloak/keycloak/live_test.go`, which runs the
tools and the trigger against this container when `KEYCLOAK_LIVE_URL` is set.

The removal step deletes `/contractors` through the Admin REST API as the bootstrap admin; the break step deletes
`/finance` before the first run.

Source: the realm representation of Keycloak's Admin REST API, https://www.keycloak.org/docs-api/latest/rest-api/
(`RealmRepresentation`, `GroupRepresentation`, `ClientRepresentation`, `RoleRepresentation`, `UserRepresentation`),
and the import format in https://www.keycloak.org/server/importExport.
