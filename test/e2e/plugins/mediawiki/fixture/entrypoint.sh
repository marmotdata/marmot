#!/bin/sh
# Installs MediaWiki on SQLite without the web installer, then hands over to the image's Apache. The server URL is fixed, so the links the wiki reports are the same whatever host port the run publishes.
set -eu
cd /var/www/html
if [ ! -f LocalSettings.php ]; then
  mkdir -p /var/www/data
  php maintenance/run.php install \
    --dbtype sqlite --dbpath /var/www/data --dbname e2e_wiki \
    --server http://wiki.e2e.test --scriptpath "" --lang en \
    --extensions TextExtracts --skins Vector \
    --pass e2e-admin-password-1 "E2E Wiki" Admin
  cat >> LocalSettings.php <<'PHP'
$wgEnableUploads = false;
$wgJobRunRate = 0;
$wgRCMaxAge = 90 * 86400;
$wgEnableBotPasswords = true;
// The tools test signs in once per call.
$wgPasswordAttemptThrottle = false;
PHP
  chown -R www-data:www-data /var/www/data
fi
exec apache2-foreground
