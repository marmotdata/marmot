# MediaWiki fixture

A real MediaWiki 1.47.1 (the official `mediawiki` image, pinned by digest) on SQLite, tier A, in one container.

`fixture/entrypoint.sh` installs the wiki with `maintenance/install.php` before Apache starts, with the TextExtracts extension and a fixed server URL (`http://wiki.e2e.test`), so the links the wiki reports do not depend on the published port. The test then pipes `fixture/seed.sh` into the container, which creates Ada and the bot account MarmotBot with a bot password, writes the pages with `maintenance/edit.php` and protects Runbooks with `maintenance/protect.php`. MediaWiki picks page IDs, so the test reads them by title and passes them to `expected.json` as variables.

The pipeline signs in with the bot password. `fixture/entrypoint.sh` adds a hook that keeps the pages named in `/var/www/data/limited.txt` from everyone but bots and administrators, as an extension such as Lockdown would, and `seed.sh` names Pay bands there. The tool calls run the built plugin over its gRPC protocol through `fixture/toolcall`, signed in with the bot password, against the same wiki.

- Removal: `fixture/remove.sh` deletes E2E Wiki:Style guide with `maintenance/deleteBatch.php`.
- Limiting: `fixture/limit.sh` adds Runbooks to the limited pages, which withdraws it and the Operations category.
- Private wiki: `fixture/private.sh` closes the wiki to people who are not signed in. The run catalogues every page, Pay bands included, and keeps the texts closed while the hook is there.
- Break: `fixture/break.sh` deletes Orders pipeline before the first run.

The container idles at about 60 MB and peaked under 100 MB during a full run, well inside its 256 MB limit.
