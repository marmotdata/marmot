package sqlguard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The functions are PostgreSQL 19's volatile ones, and those of pg_stat_statements.
func TestFunctionsThatChangeTheServer(t *testing.T) {
	for _, name := range strings.Fields(`pg_create_logical_replication_slot pg_create_physical_replication_slot pg_copy_logical_replication_slot pg_copy_physical_replication_slot pg_drop_replication_slot pg_replication_slot_advance pg_sync_replication_slots
		pg_logical_emit_message pg_logical_slot_get_changes pg_logical_slot_get_binary_changes pg_logical_slot_peek_changes pg_logical_slot_peek_binary_changes
		pg_replication_origin_advance pg_replication_origin_create pg_replication_origin_drop pg_replication_origin_session_reset pg_replication_origin_session_setup pg_replication_origin_xact_reset pg_replication_origin_xact_setup
		pg_backup_start pg_backup_stop pg_start_backup pg_stop_backup pg_create_restore_point pg_switch_wal pg_promote pg_wal_replay_pause pg_wal_replay_resume pg_export_snapshot
		pg_log_backend_memory_contexts pg_log_standby_snapshot pg_rotate_logfile pg_reload_conf pg_cancel_backend pg_terminate_backend
		pg_stat_reset pg_stat_reset_shared pg_stat_reset_backend_stats pg_stat_statements_reset pg_stat_force_next_flush pg_clear_attribute_stats pg_clear_relation_stats pg_restore_attribute_stats pg_restore_relation_stats
		pg_import_system_collations pg_nextoid pg_stop_making_pinned_objects pg_extension_config_dump binary_upgrade_set_next_pg_type_oid binary_upgrade_create_empty_extension brin_summarize_range brin_summarize_new_values brin_desummarize_range gin_clean_pending_list lowrite pg_lock_status pg_stat_get_activity pg_stat_get_backend_activity`) {
		assert.Error(t, CheckReadOnly("SELECT "+name+"()"), name)
		assert.Error(t, CheckReadOnly("SELECT * FROM pg_catalog."+name+"('a')"), name)
	}
}

func TestFunctionsThatReadTheServer(t *testing.T) {
	for _, call := range strings.Fields(`pg_current_wal_lsn() pg_current_wal_insert_lsn() pg_last_wal_replay_lsn() pg_last_xact_replay_timestamp() pg_is_in_recovery() pg_is_wal_replay_paused() pg_get_wal_replay_pause_state() pg_wal_lsn_diff('0/1','0/0')
		pg_stat_get_numscans(1) pg_stat_get_xact_numscans(1) pg_stat_get_io() pg_stat_get_db_numbackends(1) pg_stat_get_backend_pid(1) pg_stat_have_stats('a',1,1) pg_stat_statements(true) pg_stat_statements_info() pg_show_replication_origin_status() pg_control_checkpoint() pg_current_logfile()
		pg_database_size('a') pg_relation_size('a') pg_total_relation_size('a') pg_table_size('a') pg_indexes_size('a') pg_partition_tree('a') pg_sequence_last_value(1) pg_xact_commit_timestamp('1') txid_status(1)
		now() clock_timestamp() timeofday() random() random_normal() gen_random_uuid() uuidv4() uuidv7() array_shuffle('{1}') currval('a') lastval()`) {
		assert.NoError(t, CheckReadOnly("SELECT "+call), call)
	}
	for _, statement := range []string{"SELECT * FROM pg_replication_slots", "SELECT * FROM pg_stat_statements", "SELECT pg_create_date, pg_log_level FROM t"} {
		assert.NoError(t, CheckReadOnly(statement), statement)
	}
}

func TestFunctionsThatRunATextAsSQL(t *testing.T) {
	for _, statement := range []string{
		"SELECT query_to_xml('SELECT 1', true, false, '')", "SELECT query_to_xmlschema('SELECT 1', true, false, '')", "SELECT pg_catalog.query_to_xml_and_xmlschema('SELECT 1', true, false, '')",
		`SELECT "query_to_xml"('SELECT 1', true, false, '')`, "SELECT Query_To_XML /* a */ ('SELECT 1', true, false, '')",
		"SELECT * FROM ts_stat('SELECT words FROM notes')", "SELECT * FROM ts_stat('SELECT words FROM notes', 'ab')",
		"SELECT * FROM crosstab('SELECT 1, 2, 3') AS c(a int, b int)", "SELECT * FROM crosstab3('SELECT 1, 2, 3')", "SELECT * FROM crosstab_hash('SELECT 1', 'SELECT 2')",
		"SELECT * FROM connectby('tree', 'id', 'parent', '1', 0) AS c(id int, parent int, level int)", "SELECT * FROM xpath_table('id', 'doc', 'docs', '/a', 'true') AS x(id int, a text)",
		"SELECT ts_rewrite('a & b'::tsquery, 'SELECT t, s FROM aliases')", `SELECT public."ts_rewrite"(q, 'SELECT t, s FROM aliases') FROM t`, "SELECT ts_rewrite(q, x.y) FROM t",
		"SELECT ts_rewrite(coalesce(q, r, w), concat('SELECT t, ', 's', ' FROM aliases'))", "SELECT ts_rewrite(q, (ARRAY['SELECT t, s FROM aliases', 'b', 'c'])[1])", "SELECT ts_rewrite(q, 'a' /* , , */)",
		"SELECT ts_rewrite(ts_rewrite(q, 'a', 'b'), 'SELECT t, s FROM aliases')",
	} {
		assert.ErrorContains(t, CheckReadOnly(statement), "write that query itself", statement)
	}
	for _, statement := range []string{
		"SELECT ts_rewrite('a & b'::tsquery, 'a'::tsquery, 'c'::tsquery)", `SELECT "ts_rewrite"(ts_rewrite(q, 'a', 'b'), plainto_tsquery('a, b'), 'c') FROM t`,
		"SELECT ts_rewrite, ts_stat, crosstab FROM t", "SELECT 'query_to_xml(' || a FROM t", "SELECT table_to_xml('parcels', true, false, '')", "SELECT ts_rank(a, b), ts_headline('a', q) FROM t",
	} {
		assert.NoError(t, CheckReadOnly(statement), statement)
	}
}
