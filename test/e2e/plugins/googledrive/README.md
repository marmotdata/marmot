# googledrive

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for three Google hosts. The plugin uses
the Google API client's default endpoints and has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

| Host and endpoint | Fixture |
|---|---|
| `POST oauth2.googleapis.com/token` (JWT bearer grant) | an access token for the throwaway service account key the test generates |
| `GET www.googleapis.com/drive/v3/files` with the plugin's `fields`, `q=trashed = false`, `pageSize=1000`, all-drives flags, and two pages by `pageToken` | two folders, a spreadsheet, a PDF in a subfolder and a text file at the root |
| `GET sheets.googleapis.com/v4/spreadsheets/{id}?fields=sheets.properties` | the forecast's only sheet's properties (Sheets API v4 `spreadsheets.get` with a field mask) |
| `GET sheets.googleapis.com/v4/spreadsheets/{id}?includeGridData=true&ranges='Q1'!1:1` | that sheet's header row, asked for by name |

Drive and Sheets requests must carry `Authorization: Bearer ya29.e2e-access-token`. `fixture/remove` drops notes.txt
from page 2. `fixture/break` changes budget.pdf's description and drops notes.txt (P2-27).

`fixture/worksheets` (`TestGoogleDriveWorksheets`) makes the forecast two sheets, Q1 and a hidden Scratch, answered as the Sheets API documents: a range with no sheet name addresses the first visible sheet and the response holds only the sheets that intersect the requested ranges, so `ranges=1:1` returns Q1 alone; a `fields=sheets.properties` request returns both sheets, and a request for `'Q1'!1:1` and `'Scratch'!1:1` returns both header rows. `fixture/folder` (`TestGoogleDriveFolder`) answers `q=trashed = false and '<id>' in parents` with the direct children only, as Drive documents, for Finance and its Reports subfolder; the plugin promises "this folder and everything under it", so it must walk into Reports (audit B6).

Sources: the Drive API v3 (revision 20261123) and Sheets API v4 (revision 20261202) discovery documents, read 2026-12-08, the descriptions Google publishes for these APIs and
that `google.golang.org/api` is generated from. They are https://www.googleapis.com/discovery/v1/apis/drive/v3/rest and
https://sheets.googleapis.com/$discovery/rest?version=v4. Also the references
https://developers.google.com/drive/api/reference/rest/v3/files/list and
https://developers.google.com/sheets/api/reference/rest/v4/spreadsheets/get, and the service account flow at
https://developers.google.com/identity/protocols/oauth2/service-account, the A1 notation guide https://developers.google.com/workspace/sheets/api/guides/concepts and https://developers.google.com/workspace/drive/api/guides/search-files. Check these when updating the fake.
