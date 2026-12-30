The Dropbox plugin catalogues the folders you name and the shared and team folders your account has added to its Dropbox, with the documents in them. The policies, specs and runbooks a team keeps in Dropbox then sit in the catalog next to the data they describe. Each folder contains its subfolders and documents. The text of Markdown, plain text and Dropbox Paper documents becomes their documentation, up to 128 KiB each, with Paper documents exported as Markdown. PDF and Word documents are catalogued without their text.

A folder that does not inherit the members of the folder it is in is left out with everything in it, unless `folders` names it or a folder in it. So is a shared folder missing from the list of them Dropbox gives. The tools and the `file_changed` trigger leave out the same, unless their own list of folders names it: a file or folder in one is answered for as if it weren't there. Something limited later leaves the catalog with the next run. What people wrote on it in Marmot is put away and comes back with it.

Search and assistants read the text only of documents in a folder shared with the whole team, through the group of everyone that Dropbox keeps itself. For any other document, `text_closed_reason` says what opens its text, and people still see it in Marmot. If your account sees only what everyone may, turn on `include_limited` to open them all. Naming a folder in `folders` only narrows what is read.

For a Dropbox team with a team space, paths are read from the root of the team space, so `/Finance` names the team's Finance folder. A shared folder records the display names of its owners, and, if you opt in, of the people and groups it is shared with. The plugin never reads email addresses, account IDs, who last changed a file, invitees, file revisions, comments or file requests. A document records a shared link only when the link already lets anyone open it.

A request Dropbox refuses, a folder that cannot be listed or a document whose text cannot be read fails the run. A partial read therefore never removes what the catalog holds. A rate-limited request is retried after the wait Dropbox asks for, up to a minute.

## Before you start

Create an app in the [Dropbox App Console](https://www.dropbox.com/developers/apps) with **Scoped access** and **Full Dropbox** access, and give it these scopes on its **Permissions** tab:

- `files.metadata.read` and `sharing.read` to list folders, shared folders and shared links. The tools and the trigger need both too.
- `files.content.read` to read document text and for the tools.
- `account_info.read`, which every app has, to find a team space.

Sign in as the Dropbox user whose folders you want to catalog and generate a refresh token for the app through its OAuth flow with `token_access_type=offline`. The app key and refresh token are enough when the token came from a PKCE sign-in; otherwise also give the app secret. An access token from the App Console works for a quick try, but Dropbox expires it after four hours.

A pipeline connected to Dropbox sees what the person who connected can see. An app in development status can be connected by a limited number of users until Dropbox approves it for production.

## Naming

Folders and documents are named by their Dropbox ID, which survives a rename or a move. MRNs are lower-case and Dropbox IDs are not, so the ID is written in hex: the file with ID `id:a4ayc_80_OEAAAAAAAAAXw` is `mrn://asset/file/dropbox/6b86b273ff34fce1000000000000005f`. The `path` metadata says where each sits. Set `zone` when you catalogue more than one Dropbox account or team.
