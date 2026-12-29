The GitBook plugin catalogues GitBook: the organizations your token belongs to, their collections and spaces, the pages in each space with their text as documentation, and the sites that publish the spaces. Each organization holds its collections and sites, each collection its nested collections and spaces, each space its pages and each page the pages nested under it, so the catalog keeps GitBook's tree. A page that links to another page draws a `REFERENCES` edge to it, a site draws one to each space it publishes, and a space kept in sync with a GitHub or GitLab repository through Git Sync draws one to that repository.

People are left out by default. With member names turned on, an organization lists its members' display names; email addresses, photos and roles are never read, and a person mentioned in a page or named in a table is left out of the page's text. Change request contents, comments, permissions and Git Sync installation settings are never read. A published address is recorded only for public and unlisted content, never for share-link or visitor-auth content, and every address is kept without its query string.

## Before you start

Create a personal access token in GitBook under **Settings > Developer settings**. The plugin sees what the token's owner can see, and everyone who can view assets in Marmot sees what the plugin catalogues, so create it as a member who sees only what everyone may. With OAuth, the scopes are `organization:read` and `space:read`, plus `site:read` for sites and `organization:members:read` for member names. Tools that propose page changes need `space:write`; nothing the plugin does needs `change-request:merge`.

A collection or space whose default access is **No access** is left out, with everything below it, unless the space is public or you name it in `spaces`. So is a site with that setting that isn't public, and a space that inherits its access from such a site or collection. A space that people were added to one by one, on top of a default that lets every member in, stays. If GitBook gives no default access for anything in an organization, nothing is left out and the run logs a warning.

To connect instead, the Marmot instance needs a GitBook OAuth app registered with the same scopes. Marmot exchanges the connection for an access token before every run. Without an app, a connected pipeline fails with a message saying so, and you set a token instead.

## Naming

Organizations, collections, spaces and sites are named by their GitBook ID, and a page by its space's ID and its own, for example `mrn://asset/page/gitbook/<space>.<page>`. A Git-synced space's repository is named the way the GitHub plugin (`<owner>.<repo>`) or the GitLab plugin (`<host>.<group>.<project>`) names it, so the edge joins the repository those plugins catalogue. When that plugin runs with a zone, map the repository host to it in the repository zones, and name self-hosted GitHub Enterprise or GitLab hosts in the repository hosts.

## Limits

Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal. Each page's document is read on its own, and up to 128 KiB of each page's text is kept. A rate-limited request is retried after GitBook's `Retry-After` or `X-RateLimit-Reset`, up to a minute. GitBook reports a synced space's folder URL rather than its branch, so a branch whose name holds a slash is recorded only up to the slash.
