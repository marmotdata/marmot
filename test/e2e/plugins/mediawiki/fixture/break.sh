# Break: deletes the orders pipeline page before the first run, so the run no longer matches expected.json.
set -eu
cd /var/www/html
echo "Orders pipeline" | php maintenance/run.php deleteBatch -u Admin -r "E2E break" >/dev/null
