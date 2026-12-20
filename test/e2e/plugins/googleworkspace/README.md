# googleworkspace

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for three Google hosts. The plugin uses
the Google API client's default endpoints and has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

| Host and endpoint | Fixture |
|---|---|
| `POST oauth2.googleapis.com/token` (JWT bearer grant) | an access token for the throwaway service account key the test generates |
| `GET admin.googleapis.com/admin/directory/v1/groups` with `customer=my_customer`, `maxResults=200` and the plugin's `fields`, two pages by `pageToken` | Engineering (with an alias), Data, then Admins (no description) |
| `GET .../groups/{id}/members` | Engineering: Ada (owner), a suspended user, the Data group and an external `gmail.test` member; Data: Grace and Linus (manager); Admins: none |
| `GET .../users/{email}?viewType=domain_public&fields=primaryEmail,name/fullName` | full user records for Ada, Grace and Linus, carrying phone numbers, a home address, a manager, a job title and cost centre, an employee ID and a custom schema value the plugin must not catalogue; 404 for the external member |
| `GET .../customer/my_customer/orgunits?type=all` | /Engineering, /Engineering/Data and /Sales, the top-level ones naming the root unit as their parent |
| `GET www.googleapis.com/drive/v3/drives?useDomainAdminAccess=true` | Engineering (restrictions on) and Finance (hidden) |
| `GET /drive/v3/files/{drive}/permissions` with `supportsAllDrives` and `useDomainAdminAccess` | Engineering: the eng and data groups, an individual user (Ada, which must not be catalogued) and the domain; Finance: an individual user and an uncatalogued finance group |
| `GET /drive/v3/files` with `corpora=drive`, the drive ID and a top-level folder query | Engineering: the RFCs folder; Finance: 404, as Google answers a shared drive the admin is not a member of |

Directory and Drive requests must carry `Authorization: Bearer ya29.e2e-access-token`. `fixture/remove` drops Finance
from the shared drive list. `fixture/break` redescribes Engineering and drops Data from the first page of groups.

Sources: Google's published discovery documents, which `google.golang.org/api` is generated from: the Admin SDK
Directory API (`directory_v1`, revision 20261104) at https://admin.googleapis.com/$discovery/rest?version=directory_v1,
the Drive API v3 (revision 20261206) at https://www.googleapis.com/discovery/v1/apis/drive/v3/rest and the Admin SDK
Reports API (`reports_v1`, revision 20261209, used by the trigger's unit tests) at
https://admin.googleapis.com/$discovery/rest?version=reports_v1. Also the references
https://developers.google.com/workspace/admin/directory/reference/rest/v1/groups/list,
https://developers.google.com/workspace/admin/directory/reference/rest/v1/members/list,
https://developers.google.com/workspace/drive/api/reference/rest/v3/drives/list and the service account flow at
https://developers.google.com/identity/protocols/oauth2/service-account. Check these when updating the fake.
