# googledrive

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for three Google hosts. The plugin uses
the Google API client's default endpoints and has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

| Host and endpoint | Fixture |
|---|---|
| `POST oauth2.googleapis.com/token` (JWT bearer grant) | an access token for the throwaway service account key the test generates |
| `GET www.googleapis.com/drive/v3/files` with the plugin's `fields`, `q=trashed = false`, `pageSize=1000`, all-drives flags, and two pages by `pageToken` | two folders, a spreadsheet, a PDF in a subfolder and a text file at the root |
| `GET sheets.googleapis.com/v4/spreadsheets/{id}?includeGridData=true&ranges=1:1` | a sheet with a header row and a hidden empty sheet |

Drive and Sheets requests must carry `Authorization: Bearer ya29.e2e-access-token`. `fixture/remove` drops notes.txt
from page 2. `fixture/break` changes budget.pdf's description.

Sources: the Drive API v3 and Sheets API v4 discovery documents, the descriptions Google publishes for these APIs and
that `google.golang.org/api` is generated from. They are https://www.googleapis.com/discovery/v1/apis/drive/v3/rest and
https://sheets.googleapis.com/$discovery/rest?version=v4. Also the references
https://developers.google.com/drive/api/reference/rest/v3/files/list and
https://developers.google.com/sheets/api/reference/rest/v4/spreadsheets/get, and the service account flow at
https://developers.google.com/identity/protocols/oauth2/service-account. Check these when updating the fake.
