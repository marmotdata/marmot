# dropbox

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `api.dropboxapi.com`, Dropbox's RPC
host, and `content.dropboxapi.com`, its content host, where documents are downloaded and Paper documents exported. The
plugin has no setting for either address, so it reaches them through `HTTPS_PROXY`, and the proxy answers with a
certificate signed by the stack's test CA. The plugin never calls `www.dropbox.com`, where a browser goes to connect a
pipeline to Dropbox; the test checks it sent nothing there. The mappings were written from Dropbox's published API
spec, not recorded from an account.

| Route | Fixture |
|---|---|
| `POST /oauth2/token` | the refresh token grant, matched on `grant_type`, `refresh_token`, `client_id` and `client_secret` |
| `users/get_current_account` | a team account whose team space root is 7000, with its email, account ID and team member ID as traps |
| `sharing/list_folders` and `/continue` | Legal (mounted at `/Policies/Legal`), the Handbook team folder and an unmounted folder |
| `sharing/list_shared_links` (two pages) | a public link to `guide.md`, a team-only link to `notes.txt` |
| `files/get_metadata` | `/Policies`, `/policies/legal` and `/handbook` |
| `files/list_folder` and `/continue` | `/Policies` over two pages: `guide.md`, Legal, `notes.txt`, `ledger.csv`, `Terms.paper`, `contract.pdf`, `archive.md` and a deleted entry; `/handbook`: `welcome.md` |
| `sharing/list_folder_members` and `/continue` | Legal's members with emails, account IDs and an invitee; Handbook's group, which is the one of the whole team |
| `files/list_revisions` | a revision of `guide.md` the plugin must never read |
| `content: files/download` | the text of `guide.md`, `notes.txt`, `archive.md` and `welcome.md` |
| `content: files/export` | `Terms.paper` as Markdown |

Every request after the account read must carry `Dropbox-API-Path-Root: {".tag": "root", "root": "7000"}`, so the
test fails if the plugin stops reading from the team space. `archive.md` and `notes.txt` have IDs that differ only in
case, so the test also fails if two such files share an MRN. The answers carry privacy traps; the test fails if any of
them appears in an asset or if the plugin asks for revisions, comments or file requests. Marmot keeps a run's
documentation as a count, so the test checks that five documents carried text and the full text of `guide.md`.
`fixture/remove` lists the Legal folder without `contract.pdf`. `fixture/break` renames the Legal folder.

Source, read 2026-12-21: the Dropbox API spec (https://github.com/dropbox/dropbox-api-spec, commit `c6becae`, MIT),
`files.stone` (`Metadata`, `FileMetadata`, `FolderMetadata`, `DeletedMetadata`, `SharingInfo`, `ExportInfo`,
`ListFolderArg`, `ListFolderResult`, `ExportArg`, `DownloadArg`, `ListRevisionsResult`), `sharing.stone`
(`SharedFolderMetadata`, `ListFoldersResult`, `SharedFolderMembers`, `UserInfo`, `GroupInfo`, `InviteeInfo`,
`SharedLinkMetadata`, `LinkPermissions`, `ListSharedLinksResult`), `users.stone` (`FullAccount`) and `common.stone`
(`PathRoot`, `RootInfo`).

The tools and the `file_changed` trigger are covered by the plugin's unit tests against a fake of the same shapes. The
suite has no way to call a plugin's tools through Marmot.
