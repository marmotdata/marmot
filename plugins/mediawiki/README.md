The MediaWiki plugin catalogues a MediaWiki wiki through its Action API, on Wikipedia-style hosts and self-hosted wikis alike: the wiki itself, the namespaces you choose, the pages in them with their wikitext converted to Markdown as documentation, and the categories those pages are in. The wiki holds its namespaces, each namespace its pages and each category its pages and subcategories. A page that links to another catalogued page draws a `REFERENCES` edge to it, a link through a redirect included, and a link to a GitHub repository or GitLab project draws one to that repository.

Redirects are not catalogued: each is recorded as an alias of the page it leads to. User pages are never read, and talk pages only when you list their namespace. People appear only by username, as a page's last editor; anonymous and temporary editors are left out, and email addresses are never read.

## Supported versions

MediaWiki 1.35 and later. A page's description is the wiki's own extract when the TextExtracts extension is installed, as on Wikipedia, and otherwise the first paragraph of its text.

## Before you start

A public wiki needs no sign-in. For a private wiki, or for tools that edit pages, create a bot password under **Special:BotPasswords** and set `username` to the login name it shows, such as `MarmotBot@marmot`. Grant it **Basic rights** for discovery; tools that edit also need **Edit existing pages**, and **High-volume editing** lets their edits be marked as bot edits when the account is in the bot group. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may read a page, so use an account that sees only what everyone may.

Instead of a bot password you can use an owner-only OAuth 2.0 consumer: register one under **Special:OAuthConsumerRegistration/propose/oauth2** with the same grants, tick **This consumer is for use only by** your account, and set `access_token` to the access token it gives you. Each wiki registers its own consumers, so this needs the OAuth extension on the wiki you catalogue.

## Naming

Every asset's name starts with the wiki's host, so two wikis never share an asset: a page is named by its page ID, which stays the same when it is renamed, for example `mrn://asset/page/mediawiki/"en.wikipedia.org".736`, and a category by its name. Repository links name the repository the way the GitHub and GitLab plugins do; add GitHub Enterprise or GitLab Self-Managed hosts with `github_hosts` and `gitlab_hosts`, and the zone of the pipeline that catalogues each host with `repo_zones`.

## Limits

The plugin reads 50 pages at a time with their text and waits whenever the wiki reports replication lag above five seconds, as Wikimedia asks of bots. A namespace that comes back empty loses the pages Marmot had of it, since a login that may no longer read them looks the same as pages somebody deleted. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text. Templates, references and files are left out of the converted text.
