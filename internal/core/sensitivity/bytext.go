package sensitivity

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Some functions take a statement, or the name of a table, as text and read what it says. The plan of a query need not name what they read, so whoever judges the query by its tables has to take such a function for one that reads everything.

var (
	// readsText are parts of names that only such functions have.
	readsText = strings.Fields(`_to_xml ts_stat ts_rewrite dblink crosstab connectby xpath_table execute_internally
		get_raw_page bt_page_items pg_read_file pg_read_binary_file pg_logical_slot_get pg_logical_slot_peek pg_get_wal_block pg_get_wal_record pg_stat_get_activity pg_stat_statements pg_prepared_statement
		json_serialize_plan json_execute_serialized_sql query_table postgres_query postgres_scan mysql_query mysql_scan sqlite_query sqlite_scan
		dictget dicthas dictisin joinget naivebayesclassifier predictxgboost hascolumnintable remotesecure clusterallreplicas mergetreeindex mergetreeanalyze mergetreecodec mergetreeprojection mergetreetextindex
		external_query result_scan remote_query table_changes read_files openquery openrowset opendatasource dbms_xmlgen dbms_xmlquery dbms_sql dburitype geturi search_preview to_query`)
	// readsTextWhole are such functions whose names are ordinary words or stand in the names of others.
	readsTextWhole = strings.Fields(`query identifier merge remote cluster dictionary agent_run data_agent_run eval loop file executable filesystem filecluster url urlcluster lo_get loread lo_export pg_cursor
		s3 s3cluster gcs cosn oss hdfs hdfscluster azureblobstorage azureblobstoragecluster arrowflight bigquery elasticsearch hive jdbc odbc mongodb mssql mysql oracle postgresql redis sqlite ytsaurus
		deltalake deltalakeazure deltalakeazurecluster deltalakecluster deltalakelocal deltalakes3 deltalakes3cluster hudi hudicluster
		iceberg icebergazure icebergazurecluster icebergcluster iceberghdfs iceberghdfscluster iceberglocal iceberglocalcluster icebergs3 icebergs3cluster
		paimon paimonazure paimonazurecluster paimoncluster paimonhdfs paimonhdfscluster paimonlocal paimons3 paimons3cluster
		prometheusquery prometheusqueryrange timeseriesdata timeseriesmetricfamilies timeseriesmetrics timeseriessamples timeseriesselector timeseriestags timeseriestimeranges traceview`)
)

// readsByText is the function in a statement that reads what a text says, or empty.
func readsByText(statement string) string {
	toks := sqlTokens(statement)
	// What names the columns of a table may stand in a comment there
	comment := slices.ContainsFunc(toks, func(t string) bool { return t == "//" || t == "#" || t == "--" || t == "/*" })
	for i, t := range toks {
		next := i + 1
		for next < len(toks) && toks[next] != "" && toks[next][0] >= utf8.RuneSelf {
			// Some dialects have blanks outside ASCII
			next++
		}
		if next >= len(toks) || toks[next] != "(" {
			continue
		}
		// Snowflake's TABLE('orders'), and a name that is written with escapes
		if slices.Contains(readsTextWhole, t) && (comment || !namesColumns(toks, i, next)) || t == "table" && next+1 < len(toks) && toks[next+1] == "''" || len(t) > 1 && strings.Contains(t, `\`) {
			return t
		}
		if i > 1 && toks[i-1] == "." {
			// Oracle's dbms_xmlgen.getxml has the telling part first
			t = toks[i-2] + "." + t
		}
		if slices.ContainsFunc(readsText, func(part string) bool { return strings.Contains(t, part) }) {
			return t
		}
	}
	if plain, whole := withoutComments(statement); whole {
		if _, _, ok := strictTokens(plain); ok {
			return ""
		}
	}
	// Where a name ends is not certain
	lower := folded(statement)
	for _, part := range readsText {
		if strings.Contains(lower, part) {
			return strings.Trim(part, "_")
		}
	}
	return ""
}

// namesColumns reports whether the brackets after a name hold the names of its columns, as in WITH url(id, total) AS (SELECT ...) and FROM orders AS url(id, total), so that it is no function.
func namesColumns(toks []string, name, bracket int) bool {
	end := bracket + 1
	for end < len(toks) && toks[end] != ")" {
		if c, _ := utf8.DecodeRuneInString(toks[end]); toks[end] != "," && c != '_' && !unicode.IsLetter(c) {
			return false
		}
		end++
	}
	if name > 0 && toks[name-1] == "as" {
		return end < len(toks)
	}
	rest := toks[min(end+1, len(toks)):]
	if len(rest) == 0 || rest[0] != "as" {
		return false
	}
	rest = rest[1:]
	for len(rest) > 0 && (rest[0] == "not" || rest[0] == "materialized") {
		rest = rest[1:]
	}
	return len(rest) > 1 && rest[0] == "(" && slices.Contains([]string{"select", "with", "values", "from", "table", "("}, rest[1])
}
