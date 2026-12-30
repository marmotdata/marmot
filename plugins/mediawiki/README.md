The MediaWiki plugin catalogues a MediaWiki wiki through its Action API, on Wikipedia-style hosts and self-hosted wikis alike: the wiki itself, the namespaces you choose, the pages in them with their wikitext converted to Markdown as documentation, and the categories those pages are in. The wiki holds its namespaces, each namespace its pages and each category its pages and subcategories. A page that links to another catalogued page draws a `REFERENCES` edge to it, a link through a redirect included, and a link to a GitHub repository or GitLab project draws one to that repository.

Redirects are not catalogued: each is recorded as an alias of the page it leads to. User pages are never read, and talk pages only when you list their namespace. People appear only by username, as a page's last editor; anonymous and temporary editors are left out, and email addresses are never read.

## Supported versions

MediaWiki 1.35 and later. A page's description is the wiki's own extract when the TextExtracts extension is installed, as on Wikipedia, and otherwise the first paragraph of its text.

## Before you start

A public wiki needs no sign-in. For a private wiki, or for tools that edit pages, create a bot password under **Special:BotPasswords** and set `username` to the login name it shows, such as `MarmotBot@marmot`. Grant it **Basic rights** for discovery; tools that edit also need **Edit existing pages**, and **High-volume editing** lets their edits be marked as bot edits when the account is in the bot group.

Instead of a bot password you can use an owner-only OAuth 2.0 consumer: register one under **Special:OAuthConsumerRegistration/propose/oauth2** with the same grants, tick **This consumer is for use only by** your account, and set `access_token` to the access token it gives you. Each wiki registers its own consumers, so this needs the OAuth extension on the wiki you catalogue.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so a page that only some may read is left out, and a line in the run says how many were. A page limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The tools and the trigger leave out the same: they answer for a limited page as if it weren't there.

MediaWiki itself lets a reader into the whole wiki or none of it. Limits on single pages or namespaces come from extensions such as Lockdown, and the wiki doesn't tell what they are set to. What the plugin does depends on the wiki:

| Wiki | What is left out |
|---|---|
| Public, and the pipeline has no account | Nothing: it reads what everyone reads |
| Public, and the pipeline has an account | Every page that can't be read without signing in, even one that every account may read |
| Private, with nothing that limits single pages | Nothing: every account reads the whole wiki |
| Private, with an extension or setting that may limit pages, with reading kept to some groups, or older than MediaWiki 1.40 | Nothing, but the texts stay closed, as the wiki doesn't tell which pages are limited |

On the last kind every page is catalogued and its text stored, but search and assistants don't read the texts. `text_closed_reason` in each page's metadata says why, and the tools and the trigger go on working. An asset with a closed text gets no description made from it. To open the texts, use an account that sees only what everyone may and turn on `include_limited`, which catalogues every page the account can read. The page-restriction hooks of AbuseFilter, Gadgets, OATHAuth, TitleBlacklist, TorBlock and Translate limit no reader and close nothing.

On a public wiki the check takes one request for every 50 pages or categories. On a private one it takes two requests in a run. A page past `max_pages` isn't checked, so what Marmot has of it stays until a run reads that far.

## Naming

Every asset's name starts with the wiki's host, so two wikis never share an asset: a page is named by its page ID, which stays the same when it is renamed, for example `mrn://asset/page/mediawiki/"en.wikipedia.org".736`, and a category by its name. Repository links name the repository the way the GitHub and GitLab plugins do; add GitHub Enterprise or GitLab Self-Managed hosts with `github_hosts` and `gitlab_hosts`, and the zone of the pipeline that catalogues each host with `repo_zones`.

## Limits

The plugin reads 50 pages at a time with their text and waits whenever the wiki reports replication lag above five seconds, as Wikimedia asks of bots. A namespace that comes back empty loses the pages Marmot had of it, since a login that may no longer read them looks the same as pages somebody deleted. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text. Templates, references and files are left out of the converted text.
