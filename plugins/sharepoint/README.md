The Microsoft 365 plugin catalogues SharePoint, OneDrive and Microsoft Teams through Microsoft Graph, so the runbook in a document library, the list a team tracks its datasets in and the channel where a pipeline's alerts land sit in the catalog next to the data they describe. It reads only the sites, teams and drives you name, never the whole tenant.

A site holds its document libraries, lists and pages, a library holds its folders and files, and a team holds its channels and the SharePoint site where its channel files are kept. The text of each site page becomes its documentation. Private and shared channels and pages that are not published are left out, as is a published page while it has changes that are not. Something limited later leaves the catalog with the next run. What people wrote on it in Marmot is put away and comes back with it. So are libraries, folders, files, lists and pages that only some of a site's people may see; see [Content only some may see](#content-only-some-may-see). The files of a private or shared channel are kept on a site of their own, which Graph doesn't tell from any other, so leave those sites and their drives out of the pipeline and out of `tools.libraries`.

Lists are catalogued with their visible columns but without their items, and file content is not read during discovery; the read tools return a file's or page's text, and recent channel messages, which Marmot treats as untrusted. The read tools reach only the sites, teams and drives the pipeline names, the sites of those teams and what `tools.teams` and `tools.libraries` name. Anything outside them, what only some may see, a page that isn't published and a private or shared channel are answered for as if they weren't there. A `channel_keyword` trigger that names a private or shared channel still watches it, but the tools can't read it or answer there. `read_file` doesn't read a page's `.aspx` file. Listing a channel's messages makes one more request, to read what kind of channel it is. Reading a file looks through the libraries of the named sites for its drive, one request for each site, unless `drives` or `tools.libraries` names it; reading a page or a file makes one more for each site named by URL and each team, until it is found. The `channel_keyword` trigger reads the channels its own settings name.

Owners come from the Microsoft 365 group: a team's owners own the team, and the owners of the group a site belongs to own the site and its libraries. A file, page or list is owned by the person who created it, and a site that belongs to no group has no owners.

A request Graph refuses, a folder that cannot be listed or a page whose content cannot be read fails the run, so a partial read never removes what the catalog holds. A rate-limited or overloaded request is retried after Graph's `Retry-After`, up to a minute.

## Content only some may see

A library, folder, file, list or page that only some of a site's people may see is left out, and a line in the run says how many were. A file that is open to everyone in a folder that isn't is catalogued without its path and link, under the nearest thing above it that everyone may see. Turn on `include_limited` to catalog everything the account sees; everyone who can view assets in Marmot then sees it, and the tools read it.

The people of a site are those who may see most of its libraries. Graph says who may see each library but not whether it keeps the site's permissions, so the plugin compares them: something is open when everyone who may see more than half of the site's libraries, its page library among them, may see it too. If most libraries of a site are limited to the same people, what those people see is catalogued, but search and assistants don't read the text of a page that is closed to a group its page library lets in. If the libraries have little in common, all of them count as limited. A sharing link doesn't open a file, and a OneDrive is its owner's alone, so it is catalogued only with `include_limited`.

Graph lists every grant only to an owner of a site. Where it doesn't tell the login who may see something, the login goes on working with the rights it has: everything is catalogued and the text of each page stored. Search and assistants don't read those texts, and `text_closed_reason` in the metadata of each page says what opens them. The run's log says how many items there are. The tools and the `new_file` trigger work with them too.

This takes a few more requests:

- For each site, three requests and one for each library and list.
- For each library, one request for about every 200 items.
- For each folder, file or page with permissions of its own, one request. Microsoft counts five resource units for each and allows an app 1,250 a minute in a tenant of up to 1,000 licences.
- For each file or page a tool reads, about five requests and one for each library of its site.

## Required permissions

Create an app registration in Microsoft Entra ID and give it these Microsoft Graph application permissions, with an administrator's consent:

- `Sites.Read.All` for sites, libraries, folders, files, lists and pages. `Sites.Selected` works too, once the app is granted read access to each site.
- `Team.ReadBasic.All` for teams and `Channel.ReadBasic.All` for channels, and for the tools that read or post messages.
- `GroupMember.Read.All` for owners.
- `ChannelMessage.Read.All` for the message read tool and the `channel_keyword` trigger.
- `Sites.ReadWrite.All`, or `Sites.Selected` with write access to the library, for the Markdown file tools.

None of these opens the texts of pages for certain, as Microsoft doesn't say what Graph tells an app that only reads. If the metadata says that a text is closed, there are three ways, from the least power to the most: an account that sees only what everyone may, with `include_limited`; a pipeline connected as an owner of the sites; or `Sites.Selected` with full control of the sites to catalog alone. `Sites.FullControl.All` isn't needed.

To sign in with Marmot's identity, add a federated credential to the app registration that trusts Marmot's issuer; the form shows it with your pipeline's values filled in. A pipeline connected to Microsoft 365 sees what the person who connected can see. Graph lets only a signed-in person post to a channel and offers no way for an app to delete a channel message, so the posting tools need a connected pipeline or a delegated access token, and they cannot be undone.

## Naming

Assets are named by their ID, which survives a rename or a move, for example `mrn://asset/file/sharepoint/<drive-id>.<item-id>`; a file's `path` metadata says where it sits. Teams and channels use the provider `microsoft-teams`, and a OneDrive drive with the folders and files in it uses `onedrive`. Set `zone` when you catalogue more than one tenant.
