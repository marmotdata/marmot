# Removal: deletes the style guide page, the only catalogued page in Guides, so its asset and the Guides category both leave the catalog.
set -eu
cd /var/www/html
echo "E2E Wiki:Style guide" | php maintenance/run.php deleteBatch -u Admin -r "E2E removal" >/dev/null
