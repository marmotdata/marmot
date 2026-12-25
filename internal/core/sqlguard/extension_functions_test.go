package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFunctionsOfExtensions(t *testing.T) {
	for _, statement := range []string{
		"SELECT dblink('SELECT 1')", "SELECT dblink_exec('SELECT 1')", "SELECT dblink_connect('c')", "SELECT * FROM dblink_get_result('c') AS r(a int)", "SELECT dblink_open('c', 'SELECT 1')",
		"SELECT heap_force_freeze('orders'::regclass, ARRAY['(0,1)'::tid])", "SELECT pg_truncate_visibility_map('orders')", "SELECT pg_buffercache_evict_all()", "SELECT pg_buffercache_mark_dirty(1)", "SELECT pg_prewarm('orders')", "SELECT autoprewarm_dump_now()", "SELECT pg_file_unlink('a')",
		"SELECT cron.schedule('a', '* * * * *', 'SELECT 1')", "SELECT cron.unschedule(1)", "SELECT cron.schedule_in_database('a', 'b', 'c', 'd')", "SELECT cron.alter_job(1)",
		`SELECT "cron"."schedule"('a', 'b')`, "SELECT Cron /* a */ . -- b\n schedule ('a', 'b')", `SELECT shop.cron."unschedule"(1)`,
		"SELECT * FROM aws_s3.query_export_to_s3('SELECT 1', 'b', 'k', 'r')", "SELECT aws_s3.table_import_from_s3('t', '', '', 'b', 'k', 'r')", "SELECT query_export_to_s3('SELECT 1', a)",
		"SELECT * FROM aws_lambda.invoke('f', '{}'::json)",
	} {
		assert.Error(t, CheckReadOnly(statement), statement)
	}
	for _, statement := range []string{
		"SELECT jobid, status FROM cron.job_run_details", "SELECT * FROM cron.job WHERE lower(command) = 'a'", "SELECT count(*) FROM cron.job AS j (id)", "SELECT schedule(a), invoke(b) FROM t", "SELECT cron, lower(a) FROM t", "SELECT t.cron, shop.schedule(a) FROM t",
		"SELECT ts_status(a), ts_statistics(b) FROM t", "SELECT ts_rewrites(a, b) FROM t", "SELECT ts_stat FROM t",
		"SELECT * FROM pgr_dijkstra('SELECT id, source, target, cost FROM edges', 1, 2)", "SELECT * FROM heap_page_items(get_raw_page('a', 0))", "SELECT * FROM pg_buffercache_summary()", "SELECT * FROM pgstattuple('a')",
	} {
		assert.NoError(t, CheckReadOnly(statement), statement)
	}
}
