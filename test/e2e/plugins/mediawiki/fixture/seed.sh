# Seeds the wiki through MediaWiki's own maintenance scripts. The test pipes this file to sh inside the container, as www-data. A bot password is 32 characters from 0-9 and a-w, or MediaWiki does not treat the login as one.
set -eu
cd /var/www/html
m() { php maintenance/run.php "$@"; }
m createAndPromote --force Ada e2e-ada-password-1 >/dev/null
m createAndPromote --force --bot MarmotBot e2e-bot-password-1 >/dev/null
m createBotPassword --appid marmot --grants basic,highvolume,editpage MarmotBot e2ebotpassword00000000000000000a >/dev/null
edit() { m edit --user Ada --summary "Seed $1" "$1" >/dev/null; }

edit "Main Page" <<'WIKI'
Welcome to the '''E2E Wiki'''. Start at [[Orders pipeline]].
WIKI

edit "Runbooks" <<'WIKI'
Top runbooks for the data platform.

Ask [[User:Ada|Ada]] when in doubt.

[[Category:Operations]]
WIKI

edit "Ops runbooks" <<'WIKI'
#REDIRECT [[Runbooks]]
WIKI

edit "Orders pipeline" <<'WIKI'
The '''orders pipeline''' loads orders nightly into the warehouse.

It follows the [[Ops runbooks]] and the [[E2E Wiki:Style guide|style guide]]. Code lives in [https://github.com/acme/orders-pipeline/tree/main the repository] and the loader in [https://gitlab.com/acme/data/loaders/-/blob/main/README.md GitLab].

== Steps ==
* Extract
* Load

{{Missing template}}

[[Category:Pipelines]]
WIKI

edit "E2E Wiki:Style guide" <<'WIKI'
How we write pages. Back to the [[Main Page]].

[[Category:Guides]]
WIKI

edit "User:Ada" <<'WIKI'
Ada's own page, which no pipeline may read. Links to [[Runbooks]].

[[Category:Guides]]
WIKI

edit "Talk:Runbooks" <<'WIKI'
Should we split this page? [[Category:Operations]]
WIKI

edit "Category:Pipelines" <<'WIKI'
Pipelines that move data.

[[Category:Data platform]]
WIKI

edit "Category:Data platform" <<'WIKI'
Everything about the data platform.
WIKI

edit "Pay bands" <<'WIKI'
What everyone earns, for a few eyes only. [[Category:Salaries]]
WIKI
echo "Pay bands" > /var/www/data/limited.txt

m protect --user Admin --reason "Seed" Runbooks >/dev/null
m runJobs >/dev/null
