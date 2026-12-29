The Box plugin catalogues your enterprise's metadata templates and security classification labels, and the folders and documents under the Box folders you name, so the contracts, policies and specs a team keeps in Box sit in the catalog next to the data they describe. Each folder contains its subfolders and documents, and each metadata template has a `DEPENDS_ON` edge to every document it is applied to, so a template's lineage shows what a change to it would touch. A template's fields become its columns, with their types and options.

Each folder and document records its classification label, the names of the templates applied to it and who a shared link to it lets in. A document also records its metadata values and, for the file types you allow, the first 128 KiB of the text Box extracts from it, as documentation. Text Box has not extracted yet is picked up by a later run.

People appear by display name only, as owners. The plugin never reads email addresses, the people a folder is shared with, shared link URLs, comments, versions or file content beyond Box's extracted text. It records the names of the groups that collaborate on a folder.

A request Box refuses, a folder that cannot be listed or a document whose metadata or text cannot be read fails the run, so a partial read never removes what the catalog holds. A rate-limited request is retried after Box's `Retry-After`, up to a minute.

## Before you start

Create a Platform App in the Box Developer Console with **Server Authentication (Client Credentials Grant)** and the **App + Enterprise Access** level, and have a Box admin authorise it under **Integrations**, **Platform Apps Manager** in the Admin Console. The app signs in as its service account, which sees only the folders shared with it, so invite it as a viewer to each folder you catalogue. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may see a folder, so share only folders everyone may see with it. Give the app these scopes:

- **Read all files and folders stored in Box** to catalogue.
- **Write all files and folders stored in Box** for the metadata and classification tools, and editor access to the folders tools may change.
- **Manage enterprise properties** for the triggers' enterprise event stream.

A developer token works for a quick try, but Box expires it after an hour. A pipeline connected to Box sees what the person who connected can see; an admin may need to allow Marmot's app under **Integrations** first.

## Naming

Folders and documents are named by their Box ID, which survives a rename or a move, for example `mrn://asset/document/box/1234567890`; the `path` metadata says where each sits. Templates are named by their template key and classification labels by their ID. Set `zone` when you catalogue more than one Box enterprise.
