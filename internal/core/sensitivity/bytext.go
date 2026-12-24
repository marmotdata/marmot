package sensitivity

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Some functions take a statement, or the name of a table, as text and read what it says. The plan of a query need not name what they read, so whoever judges the query by its tables has to take such a function for one that reads everything.

var (
	// readsText are parts of names that only such functions have.
	readsText = strings.Fields(`_to_xml ts_stat dblink crosstab connectby xpath_table execute_internally
		json_serialize_plan json_execute_serialized_sql query_table postgres_query postgres_scan mysql_query mysql_scan sqlite_query sqlite_scan
		dictget joinget remotesecure clusterallreplicas mergetreeindex external_query result_scan remote_query table_changes read_files
		openquery openrowset opendatasource dbms_xmlgen dbms_sql dburitype
		dicthas dictisin hascolumnintable search_preview to_query ts_rewrite get_raw_page dbms_xmlquery geturi`)
	// readsTextWhole are such functions whose names are ordinary words.
	readsTextWhole = strings.Fields("query identifier merge remote cluster dictionary agent_run data_agent_run")
)

// readsByText is the function in a statement that reads what a text says, or empty.
func readsByText(statement string) string {
	toks := sqlTokens(statement)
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
		if slices.Contains(readsTextWhole, t) || t == "table" && next+1 < len(toks) && toks[next+1] == "''" || len(t) > 1 && strings.Contains(t, `\`) {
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
