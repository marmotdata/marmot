The Microsoft 365 plugin catalogues SharePoint, OneDrive and Microsoft Teams through Microsoft Graph, so the runbook in a document library, the list a team tracks its datasets in and the channel where a pipeline's alerts land sit in the catalog next to the data they describe. It reads only the sites, teams and drives you name, never the whole tenant.

A site holds its document libraries, lists and pages, a library holds its folders and files, and a team holds its channels and the SharePoint site where its channel files are kept. The text of each site page becomes its documentation. Private and shared channels and pages that are not published are left out, as is a published page while it has changes that are not. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it. A file, folder, list or page can have permissions of its own, which Graph does not report: everyone who can view assets in Marmot sees its name, and a page's text, and whoever may use `read_file` reads such a file's text too, so sign in with an account or app that reads only what everyone may see. The same goes for the files of a private or shared channel: they are kept on a site of their own, which Graph doesn't tell from any other, so leave those sites and their drives out of the pipeline and out of `tools.libraries`.

Lists are catalogued with their visible columns but without their items, and file content is not read during discovery; the read tools return a file's or page's text, and recent channel messages, which Marmot treats as untrusted. The read tools reach only the sites, teams and drives the pipeline names, the sites of those teams and what `tools.teams` and `tools.libraries` name. Anything outside them, a page that isn't published and a private or shared channel are answered for as if they weren't there. A `channel_keyword` trigger that names a private or shared channel still watches it, but the tools can't read it or answer there. `read_file` doesn't read a page's `.aspx` file. Listing a channel's messages makes one more request, to read what kind of channel it is. Reading a file looks through the libraries of the named sites for its drive, one request for each site, unless `drives` or `tools.libraries` names it; reading a page or a file makes one more for each site named by URL and each team, until it is found. The `channel_keyword` trigger reads the channels its own settings name.

Owners come from the Microsoft 365 group: a team's owners own the team, and the owners of the group a site belongs to own the site and its libraries. A file, page or list is owned by the person who created it, and a site that belongs to no group has no owners.

A request Graph refuses, a folder that cannot be listed or a page whose content cannot be read fails the run, so a partial read never removes what the catalog holds. A rate-limited or overloaded request is retried after Graph's `Retry-After`, up to a minute.

## Required permissions

Create an app registration in Microsoft Entra ID and give it these Microsoft Graph application permissions, with an administrator's consent:

- `Sites.Read.All` for sites, libraries, folders, files, lists and pages. `Sites.Selected` works too, once the app is granted read access to each site.
- `Team.ReadBasic.All` for teams and `Channel.ReadBasic.All` for channels, and for the tools that read or post messages.
- `GroupMember.Read.All` for owners.
- `ChannelMessage.Read.All` for the message read tool and the `channel_keyword` trigger.
- `Sites.ReadWrite.All`, or `Sites.Selected` with write access to the library, for the Markdown file tools.

To sign in with Marmot's identity, add a federated credential to the app registration that trusts Marmot's issuer; the form shows it with your pipeline's values filled in. A pipeline connected to Microsoft 365 sees what the person who connected can see. Graph lets only a signed-in person post to a channel and offers no way for an app to delete a channel message, so the posting tools need a connected pipeline or a delegated access token, and they cannot be undone.

## Naming

Assets are named by their ID, which survives a rename or a move, for example `mrn://asset/file/sharepoint/<drive-id>.<item-id>`; a file's `path` metadata says where it sits. Teams and channels use the provider `microsoft-teams`, and a OneDrive drive with the folders and files in it uses `onedrive`. Set `zone` when you catalogue more than one tenant.
