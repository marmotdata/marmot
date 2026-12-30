package sensitivity

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// A query is planned apart from its run, and a database leaves out of the plan what it can already tell gives no rows. This file finds the statements that name no table but those the plan named. It reads the whole statement against what SQL dialects share, and anything it cannot place, a function it does not know included, makes the statement uncertain. To allow more, teach it the word and never skip one it does not know.

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

// datesNotInMySQL are functions on dates and times that other sources have.
const datesNotInMySQL = `datepart datename datefromparts datetimefromparts datetime2fromparts datetimeoffsetfromparts smalldatetimefromparts timefromparts sysdatetime sysutcdatetime sysdatetimeoffset getutcdate eomonth datediff_big datetrunc switchoffset todatetimeoffset isdate
	make_date make_time make_timestamp make_timestamptz make_interval justify_days justify_hours justify_interval isfinite clock_timestamp statement_timestamp transaction_timestamp
	julianday unixepoch epoch epoch_ms isodow isoyear dayofweekiso weekiso months_between add_months next_day numtodsinterval numtoyminterval to_yminterval to_dsinterval
	toyyyymm toyyyymmdd toyyyymmddhhmmss toyearweek toweek toisoweek toisoyear todayofweek todayofmonth todayofyear tohour tominute tosecond tounixtimestamp
	tostartofhour tostartofminute tostartofsecond tostartoffiveminutes tostartoftenminutes tostartoffifteenminutes tostartofinterval tostartofisoyear tolastdayofmonth tolastdayofweek
	totime todate32 todatetime64 now64 formatdatetime parsedatetime parsedatetimebesteffort timeslot addyears addquarters addmonths addweeks adddays addhours addminutes addseconds
	subtractyears subtractquarters subtractmonths subtractweeks subtractdays subtracthours subtractminutes subtractseconds
	current_datetime datetime_add datetime_sub datetime_diff timestamp_add timestamp_sub timestamp_diff time_add time_sub time_diff time_trunc date_from_unix_date unix_date unix_seconds unix_millis unix_micros
	timestamp_seconds timestamp_millis timestamp_micros format_date format_datetime format_timestamp format_time parse_date parse_datetime parse_timestamp parse_time
	convert_timezone try_to_date try_to_timestamp to_timestamp_ntz to_timestamp_ltz to_timestamp_tz date_from_parts timestamp_from_parts time_slice
	to_unixtime to_unix_timestamp from_iso8601_date from_iso8601_timestamp to_iso8601 date_parse day_of_week day_of_month day_of_year week_of_year year_of_week`

var (
	// plainWords may stand in an expression or a clause, and no dialect reads a table after one.
	plainWords = wordSet(`and or not is null like ilike between true false unknown case when then else end escape collate similar to regexp rlike distinct all any some at time zone
		where group by order having limit offset window qualify asc desc nulls first last over partition rows range groups preceding following unbounded current row filter within exists div mod
		current_date current_time current_timestamp localtime localtimestamp sysdate interval year quarter month week day hour minute second years months weeks days hours minutes seconds
		date datetime timestamp timestamptz int integer bigint smallint numeric decimal real float double precision text varchar char character varying boolean bool json jsonb uuid without`)
	// neverCalled are those of them that no dialect has with a bracket after, so there they are somebody's function.
	neverCalled = wordSet("null true false unknown end zone asc desc nulls first last groups preceding following unbounded current escape similar at")
	// startValue are those that a value follows, so IN after one is not the operator.
	startValue  = wordSet("select where and or not on when then else case having by between like ilike is distinct qualify limit offset")
	afterTables = wordSet("where group order having limit offset window qualify union intersect except minus fetch")
	setWords    = wordSet("union intersect except minus")
	joinWords   = wordSet("join inner left right full outer cross natural")
	// plainFunctions work on the values they are given and read nothing else.
	plainFunctions = wordSet(`count sum avg min max stddev stddev_pop stddev_samp variance var_pop var_samp median mode percentile_cont percentile_disc approx_count_distinct
		array_agg string_agg group_concat listagg bool_and bool_or every any_value corr row_number rank dense_rank percent_rank cume_dist ntile lag lead first_value last_value nth_value
		coalesce nullif ifnull nvl isnull if iif greatest least abs ceil ceiling floor round trunc truncate sign mod power pow sqrt exp ln log log10
		lower upper initcap length char_length character_length len trim btrim ltrim rtrim substring substr left right replace concat concat_ws position strpos split_part reverse lpad rpad repeat md5
		cast try_cast safe_cast convert to_char to_date to_number to_timestamp now date time timestamp datetime year quarter month week day hour minute second dayofweek extract date_part date_trunc
		datetime_trunc timestamp_trunc date_add date_sub date_diff datediff dateadd timestampdiff timestampadd last_day age unix_timestamp from_unixtime date_format strftime curdate getdate current_date
		today yesterday todate todatetime toyear tomonth toquarter tomonday tostartofday tostartofweek tostartofmonth tostartofquarter tostartofyear countif sumif avgif uniq uniqexact
		contains instr regexp_contains regexp_like positioncaseinsensitive
		utc_timestamp utc_date utc_time weekday dayname monthname dayofmonth dayofyear makedate maketime weekofyear yearweek to_days from_days to_seconds time_to_sec sec_to_time timediff str_to_date time_format
		adddate subdate addtime subtime period_add period_diff microsecond convert_tz curtime sysdate format ` + datesNotInMySQL)
	// notInMySQL are those MySQL has not got, where they are functions somebody made.
	notInMySQL = wordSet(`median mode percentile_cont percentile_disc approx_count_distinct array_agg string_agg listagg bool_and bool_or every corr nvl iif trunc initcap len btrim strpos split_part
		try_cast safe_cast to_char to_date to_number to_timestamp date_part date_trunc datetime_trunc timestamp_trunc date_diff dateadd age strftime getdate
		today yesterday todate todatetime toyear tomonth toquarter tomonday tostartofday tostartofweek tostartofmonth tostartofquarter tostartofyear countif sumif avgif uniq uniqexact
		contains regexp_contains positioncaseinsensitive ` + datesNotInMySQL)
	// fromInside are those with FROM between their arguments, as in extract(year from placed).
	fromInside = wordSet("extract trim substring")
)

// isView reports whether an MRN is a view's, in the form it has now or had before.
func isView(mrn string) bool {
	mrn = strings.ToLower(mrn)
	return strings.HasPrefix(mrn, "mrn://asset/view/") || strings.HasPrefix(mrn, "mrn://view/")
}

// nameReader reads one statement. As with countReader, each method reports false when what it reads is not there or not certain.
type nameReader struct {
	countReader
	// ctes are the names that WITH has given by now, as it wrote them.
	ctes map[string]string
	// raw is each token as the statement writes it, and written so each table.
	raw     []string
	written map[*Asset]string
	mysql   bool
	// dotted is set where a name in backquotes can hold a dot.
	dotted bool
	// aliases are the names the statement gives to what it reads from.
	aliases []tableAlias
	// unnamed are the tables and queries it gives no other name, under their own.
	unnamed []tableAlias
	// anyLetters is how many names of any letters stood where a table's does.
	anyLetters int
	// misspelt is a name written in a way that could mean another table.
	misspelt string
	// setting is what the source is set up with under a key, such as its database.
	setting func(key string) (value string, known bool)
}

// namesAll reports whether it is certain that a statement reads no table but those given, by their MRNs and names. setting answers what its source is set up with.
func namesAll(statement string, tables []Asset, setting func(key string) (string, bool)) bool {
	return doubtOf(statement, tables, setting) == nil
}

// tableAlias is a name a statement gives to a table or a query in FROM. at is where it does, and from and to are the SELECT the name belongs to, all counted in tokens.
type tableAlias struct {
	name         string
	at, from, to int
	// table is nil for a query, whose columns have the names the statement gives them.
	table *Asset
}

// names reports whether the token at i is this alias: where it is given, or before a column that is known. Anywhere else it can be a column or stand for a whole row, as in PostgreSQL's ip.row_to_json and concat(ip.*).
func (a tableAlias) names(toks []token, i int, columns []string) bool {
	if i == a.at {
		return true
	}
	// The first token of a SELECT is the word itself
	if t := toks[i]; t.text != a.name || t.kind != wordToken && t.kind != quotedToken || i <= a.from || i+2 >= a.to {
		return false
	}
	dot, of := token{symbolToken, "."}, toks[i+2]
	if toks[i-1] == dot || toks[i+1] != dot {
		return false
	}
	if a.table != nil {
		columns = columnNamesOf(*a.table)
	}
	return (of.kind == wordToken || of.kind == quotedToken) && (of.text == "count" || slices.Contains(columns, of.text))
}

// readByName are the MRNs of the tables of which a statement names something that is no column the catalogue lists, as p.row_to_json. PostgreSQL gives the whole row to a function of that name when the table has no such column. A table with no columns listed is left out, since nothing tells them apart there.
func (r *nameReader) readByName() []string {
	var out []string
	for i, t := range r.toks {
		if t.kind != wordToken && t.kind != quotedToken || r.at(i+1) != (token{symbolToken, "."}) || r.at(i+3) == (token{symbolToken, "."}) {
			continue
		}
		of := r.at(i + 2)
		if of.kind != wordToken && of.kind != quotedToken {
			continue
		}
		// More than one where two names differ only in capitals, which look the same here
		var nearest []tableAlias
		for _, a := range slices.Concat(r.aliases, r.unnamed) {
			if a.name != t.text || i < a.from || i >= a.to {
				continue
			}
			if len(nearest) > 0 && a.to-a.from < nearest[0].to-nearest[0].from {
				nearest = nil
			}
			if len(nearest) == 0 || a.from == nearest[0].from && a.to == nearest[0].to {
				nearest = append(nearest, a)
			}
		}
		for _, a := range nearest {
			if a.table == nil || !rowsHaveFunctions(*a.table) {
				continue
			}
			listed := slices.Concat(a.table.Columns, a.table.Marked)
			if len(listed) > 0 && !slices.ContainsFunc(listed, func(c Column) bool {
				name, _, _ := strings.Cut(strings.ToLower(c.Name), ".")
				return name == of.text || strings.EqualFold(c.Name, of.text)
			}) {
				out = append(out, a.table.MRN)
			}
		}
	}
	return out
}

// rowsHaveFunctions reports whether a source is PostgreSQL or made to be like it, where p.f can be the function f of a whole row.
func rowsHaveFunctions(a Asset) bool {
	return slices.Contains([]string{"postgresql", "postgres", "timescale", "cockroachdb", "redshift", "risingwave"}, providerOf(a.MRN))
}

// columnNamesOf are the names of a table's columns in small letters.
func columnNamesOf(a Asset) []string {
	out := make([]string, 0, len(a.Columns))
	for _, c := range a.Columns {
		out = append(out, strings.ToLower(c.Name))
	}
	return out
}

// doubt is why it is not certain which tables a statement reads.
type doubt struct {
	// word is what Marmot could not place, or empty where that is no plain word. Text between quotes is left out, as it can be a value.
	word string
	// spelling is set when only the way a name is written leaves it open which table it means.
	spelling bool
}

// doubtOf is namesAll with the reason, or nil when it is certain.
func doubtOf(statement string, tables []Asset, setting func(key string) (string, bool)) *doubt {
	return doubtOfNames(statement, tables, setting, false)
}

// doubtOfNames is doubtOf, which with anyLetters set reads names of tables in any letters too. That is only for a result known to be of counts, since what else is judged by names cannot read them.
func doubtOfNames(statement string, tables []Asset, setting func(key string) (string, bool), anyLetters bool) *doubt {
	d, _, _ := namesIn(statement, tables, setting, anyLetters)
	return d
}

// namesIn is doubtOfNames with the names given to tables, and the MRNs of the tables whose whole row is read by a name after theirs, both certain only without a doubt.
func namesIn(statement string, tables []Asset, setting func(key string) (string, bool), anyLetters bool) (d *doubt, aliases []tableAlias, whole []string) {
	statement, plain := withoutComments(divided(statement, tables))
	toks, raw, ok := tokensOf(statement, anyLetters)
	if !plain || !ok {
		return &doubt{}, nil, nil
	}
	toks, raw = withoutTop(toks, raw, tables)
	r := &nameReader{countReader: countReader{toks: toks}, ctes: map[string]string{}, raw: raw, written: map[*Asset]string{}, setting: setting}
	for _, t := range tables {
		// A view's name says nothing of the tables under it
		if isView(t.MRN) {
			continue
		}
		r.assets = append(r.assets, t)
		provider := providerOf(t.MRN)
		r.mysql = r.mysql || provider == "mysql" || provider == "mariadb"
		r.dotted = r.mysql || r.dotted || provider == "clickhouse" || provider == "sqlite"
	}
	if r.take("with") && !r.with() || !r.query() {
		return &doubt{word: r.word(r.pos)}, nil, nil
	}
	if r.take(";"); !r.done() {
		return &doubt{word: r.word(r.pos)}, nil, nil
	}
	others := -r.anyLetters
	for _, t := range toks {
		if t.kind == anyLettersToken {
			others++
		}
	}
	if others > 0 {
		// One of them names something else than a table
		return &doubt{}, nil, nil
	}
	if r.misspelt != "" {
		return &doubt{word: r.misspelt, spelling: true}, nil, nil
	}
	return nil, r.aliases, r.readByName()
}

// withoutComments takes out the comments from two dashes and a space to the end of the line, the only ones every dialect reads alike. It reports false when it cannot tell where a string ends.
func withoutComments(statement string) (string, bool) {
	// BigQuery has strings between three quotes
	if strings.Contains(statement, `\`) || strings.Contains(statement, "'''") || strings.Contains(statement, `"""`) {
		return "", false
	}
	var out strings.Builder
	quote := byte(0)
	for i := 0; i < len(statement); i++ {
		c := statement[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case strings.HasPrefix(statement[i:], "-- "):
			line := strings.IndexByte(statement[i:], '\n')
			comment := statement[i:]
			if line >= 0 {
				comment = strings.TrimSuffix(comment[:line], "\r")
			}
			// Whether anything else ends the line depends on the dialect
			if strings.ContainsFunc(comment, func(c rune) bool { return c != '\t' && unicode.In(c, unicode.Cc, unicode.Zl, unicode.Zp) }) {
				return "", false
			}
			if line < 0 {
				return out.String(), true
			}
			i += line
			c = '\n'
		}
		out.WriteByte(c)
	}
	return out.String(), quote == 0
}

// word is the unquoted word at i, or empty.
func (r *nameReader) word(i int) string {
	if i < 0 || r.at(i).kind != wordToken {
		return ""
	}
	return r.at(i).text
}

func (r *nameReader) isName(i int) bool {
	return r.at(i).kind == quotedToken || r.word(i) != ""
}

// common reports whether the word at i has a meaning of its own.
func (r *nameReader) common(i int) bool {
	w := r.word(i)
	return plainWords[w] || afterTables[w] || joinWords[w] || slices.Contains(clauseWords, w) || slices.Contains(refusedWords, w)
}

func (r *nameReader) next(symbol string) bool {
	t := r.at(r.pos)
	return t.kind == symbolToken && t.text == symbol
}

func (r *nameReader) with() bool {
	for {
		name, ok := r.name()
		if !ok {
			return false
		}
		raw := r.raw[r.pos-1]
		if r.next("(") && !r.columnNames() || !r.take("as") {
			return false
		}
		r.take("not")
		r.take("materialized")
		// The name means this query only from here on, and a table of that name within it
		if !r.take("(") || !r.query() || !r.take(")") {
			return false
		}
		r.ctes[name] = raw
		if !r.take(",") {
			return true
		}
	}
}

func (r *nameReader) columnNames() bool {
	if !r.take("(") {
		return false
	}
	for {
		if _, ok := r.name(); !ok {
			return false
		}
		if !r.take(",") {
			return r.take(")")
		}
	}
}

// query reads one SELECT, or several that are put together.
func (r *nameReader) query() bool {
	for {
		if r.take("(") {
			if !r.query() || !r.take(")") {
				return false
			}
		} else {
			from, given, unnamed := r.pos, len(r.aliases), len(r.unnamed)
			if !r.take("select") || !r.words("", func(w string) bool { return w == "from" || setWords[w] }) || r.take("from") && !r.tables() {
				return false
			}
			if !r.words("", func(w string) bool { return setWords[w] }) {
				return false
			}
			for _, names := range [][]tableAlias{r.aliases[given:], r.unnamed[unnamed:]} {
				for i := range names {
					// Those of a query within have theirs
					if names[i].to == 0 {
						names[i].from, names[i].to = from, r.pos
					}
				}
			}
		}
		if !r.words("", func(w string) bool { return setWords[w] }) {
			return false
		}
		if !setWords[r.word(r.pos)] {
			return true
		}
		r.pos++
		if !r.take("all") {
			r.take("distinct")
		}
	}
}

// tables reads what follows FROM, up to the clause after it.
func (r *nameReader) tables() bool {
	if !r.table() {
		return false
	}
	for {
		switch w := r.word(r.pos); {
		case r.take(","):
			if !r.table() {
				return false
			}
		case w == "on":
			r.pos++
			if !r.words("", func(w string) bool {
				return w == "on" || afterTables[w] || joinWords[w] && !r.called() || w == ","
			}) {
				return false
			}
		case w == "using":
			r.pos++
			if !r.columnNames() {
				return false
			}
		case joinWords[w]:
			for joinWords[r.word(r.pos)] {
				if r.pos++; r.word(r.pos-1) == "join" {
					break
				}
			}
			if r.word(r.pos-1) != "join" || !r.table() {
				return false
			}
		default:
			return r.done() || r.next(")") || r.next(";") || afterTables[w]
		}
	}
}

// table reads what stands where a table does: one the plan named, a name that WITH gave, or brackets with a query or more tables in them.
func (r *nameReader) table() bool {
	if r.next("(") {
		inner := r.pos
		for r.at(inner).text == "(" && r.at(inner).kind == symbolToken {
			inner++
		}
		r.pos++
		if r.word(inner) == "select" && !r.query() || r.word(inner) != "select" && !r.tables() {
			return false
		}
		return r.take(")") && r.alias(nil, "")
	}
	var path []string
	from := r.pos
	for {
		name, _, ok := r.tableName()
		if !ok {
			return false
		}
		if r.at(r.pos-1).kind == anyLettersToken {
			r.anyLetters++
		}
		if strings.HasPrefix(r.raw[r.pos-1], "`") && !r.dotted {
			path = append(path, strings.Split(name, ".")...)
		} else {
			path = append(path, name)
		}
		if !r.take(".") {
			break
		}
	}
	raw, cte := strings.Join(r.raw[from:r.pos], ""), ""
	var found *Asset
	if len(path) == 1 {
		cte = r.ctes[path[0]]
	}
	// In another case it is the same name to some dialects and a table to others
	if cte != "" && cte != raw {
		r.misspelt = path[0]
	}
	if cte == "" {
		for i := range r.assets {
			if namedBy(r.assets[i], path) {
				if found != nil {
					r.misspelt = path[len(path)-1]
				}
				found = &r.assets[i]
			}
		}
		if found == nil {
			r.pos--
			return false
		}
		// Written in two ways it may be two tables, one of which the plan left out
		if r.written[found] != "" && r.written[found] != raw || !r.filledIn(found.MRN, len(path)) || !r.sameCase(found, raw) {
			r.misspelt = path[len(path)-1]
		}
		r.written[found] = raw
	}
	return r.alias(found, path[len(path)-1])
}

// filledIn reports whether the parts of a table's path that the statement leaves out are those its source fills in. In another schema the same name can be a view, of which a plan shows only the tables.
func (r *nameReader) filledIn(id string, written int) bool {
	path := pathOf(id)
	missing := len(path) - written
	if missing <= 0 {
		return true
	}
	set := func(key string) string { value, _ := r.setting(key); return value }
	var filled []string
	switch providerOf(id) {
	case "postgresql", "postgres", "cockroachdb", "redshift", "risingwave":
		// A connection sees one database, whichever that is
		filled = []string{path[0], "public"}
	case "duckdb":
		filled = []string{path[0], "main"}
	case "sqlite", "oracle":
		// The file, or the service of the connection
		filled = path[:1]
	case "spanner":
		// The project, instance and database of the connection, which a statement cannot name
		filled = path[:min(3, len(path)-1)]
	case "sql-server":
		filled = []string{cmp.Or(set("query_database"), set("database")), "dbo"}
	case "mysql":
		filled = []string{set("database")}
	case "mariadb":
		filled = []string{cmp.Or(set("query_database"), set("database"))}
	case "clickhouse":
		if database, known := r.setting("database"); known {
			filled = []string{cmp.Or(database, "default")}
		}
	case "bigquery":
		filled = []string{set("project_id")}
	}
	if missing > len(filled) {
		return false
	}
	for i, part := range path[:missing] {
		if !strings.EqualFold(part, filled[i]) {
			return false
		}
	}
	return true
}

// tellApart are the families of SQL Server's collations that tell some capitals apart although their names say they do not: Turkish has two letters for i, and Danish reads aa as one letter but not aA. Found by comparing all names of three ASCII characters on SQL Server 2022.
var tellApart = strings.Fields("albanian_100_ azeri_ bosnian_latin_ breton_ corsican_ croatian_ czech_ danish_ hungarian_100_ hungarian_ci_ hungarian_cp1250_ latin1_general_cp1254_ maori_ mapudungan_ serbian_ slovak_ traditional_spanish_ turkish_ uighur_ upper_sorbian_ vietnamese_ welsh_")

// sameCase reports whether a table's path is written as its source has it, where Orders and orders are two tables. An MRN has only small letters, so what the catalogue says of the table tells.
func (r *nameReader) sameCase(t *Asset, raw string) bool {
	// fold is what the source makes of a name without quotes
	fold := func(s string) string { return s }
	// schema is the one filled in where a statement leaves it out
	anyCase, anyDatabase, schema := false, false, ""
	switch providerOf(t.MRN) {
	case "mysql", "mariadb":
		// One is as the source is set up and one as the server keeps it, and only a server that ignores capitals finds it by both
		anyDatabase = strings.EqualFold(t.Database, t.Schema) && t.Database != t.Schema
		anyCase = anyDatabase
	case "clickhouse", "bigquery":
	case "sql-server":
		schema = "dbo"
		c := strings.TrimPrefix(strings.ToLower(t.Collation), "sql_")
		anyCase = strings.Contains(c, "_ci_") && !slices.ContainsFunc(tellApart, func(family string) bool { return strings.HasPrefix(c, family) })
	case "cockroachdb", "risingwave":
		schema, fold = "public", strings.ToLower
	case "snowflake":
		fold = strings.ToUpper
	default:
		return true
	}
	path := pathOf(t.MRN)
	written := strings.Split(raw, ".")
	above, last := len(path)-len(written), len(path)-1
	if above < 0 {
		return false
	}
	own := make([]string, len(path))
	for i, part := range path {
		own[i] = fold(part)
	}
	if t.Name != "" {
		own[last] = t.Name[strings.LastIndex(t.Name, ".")+1:]
	}
	if last > 1 && strings.EqualFold(t.Schema, path[last-1]) {
		own[last-1] = t.Schema
	}
	if above == last && last > 1 && schema != "" && own[last-1] != schema && !anyCase {
		return false
	}
	if last > 0 {
		database := t.Database
		if last == 1 && !strings.EqualFold(database, path[0]) {
			// Where a schema is a database, some have its name as that
			database = t.Schema
		}
		known := strings.EqualFold(database, path[0])
		if known {
			own[0] = database
		}
		for _, key := range []string{"database", "query_database", "project_id"} {
			set, _ := r.setting(key)
			switch {
			case !strings.EqualFold(set, path[0]):
			case !known:
				own[0], known = set, true
			case set != own[0] && !anyCase:
				// The source may answer from a database of the same name in other capitals
				return false
			}
		}
	}
	// dbt writes these as its project does, so small letters may be Snowflake's own or not
	if providerOf(t.MRN) == "snowflake" && slices.ContainsFunc(own[:last], func(part string) bool { return part != fold(part) }) {
		return false
	}
	for i, part := range written {
		plain := strings.Trim(part, "`\"")
		if plain == part {
			plain = fold(plain)
		}
		// A database's collation says nothing of its own name, which the server's decides
		if plain != own[above+i] && (!anyCase || above+i == 0 && !anyDatabase || !strings.EqualFold(plain, own[above+i])) {
			return false
		}
	}
	return true
}

func providerOf(name string) string {
	m, err := mrn.ParseMRN(name)
	if err != nil {
		return ""
	}
	return strings.ToLower(m.Provider)
}

func pathOf(name string) []string {
	m, err := mrn.ParseMRN(name)
	if err != nil {
		return nil
	}
	return m.Path()
}

// alias reads the name a table, or nil for a query, may be given, with names for its columns. own is what it is called without one.
func (r *nameReader) alias(table *Asset, own string) bool {
	as := r.take("as")
	if !r.isName(r.pos) || r.common(r.pos) {
		r.unnamed = append(r.unnamed, tableAlias{name: own, at: r.pos, table: table})
		return !as && !r.next("(")
	}
	r.aliases = append(r.aliases, tableAlias{name: r.at(r.pos).text, at: r.pos, table: table})
	r.pos++
	return !r.next("(") || r.columnNames()
}

// called reports whether a bracket follows the word being read.
func (r *nameReader) called() bool {
	t := r.at(r.pos + 1)
	return t.kind == symbolToken && t.text == "("
}

// words reads an expression, or several, up to a word or a comma that ends it, or the bracket around it. function is the one these are the arguments of.
func (r *nameReader) words(function string, ends func(string) bool) bool {
	// Only a list that something ends names its columns
	listed := ends != nil
	for !r.done() && !r.next(")") && !r.next(";") {
		t, w := r.at(r.pos), r.word(r.pos)
		switch {
		case ends != nil && (w != "" && ends(w) || r.next(",") && ends(",")):
			return true
		case r.next("("):
			if !r.brackets("") {
				return false
			}
		case t.kind != wordToken && t.kind != quotedToken:
			r.pos++
		case r.called() && r.at(r.pos-1).text == "." && r.at(r.pos-1).kind == symbolToken || neverCalled[w] && r.called():
			// A function with a schema is one somebody made
			return false
		case w == "in":
			// Some dialects take a table's name after it, in brackets too, and have it as a function
			before := r.pos - 1
			if r.word(before) == "not" {
				before--
			}
			if before < 0 || startValue[r.word(before)] || r.at(before).kind == symbolToken && r.at(before).text != ")" || !r.called() || r.nameAlone(r.pos+1) {
				return false
			}
			r.pos++
		case w == "exists":
			inner := r.pos + 1
			for r.at(inner).kind == symbolToken && r.at(inner).text == "(" {
				inner++
			}
			if !r.called() || r.word(inner) != "select" {
				return false
			}
			r.pos++
		case w == "start" && r.word(r.pos+1) != "with" && !r.called() && (!r.valueBefore() || listed && r.lastName()):
			r.pos++
		case w == "fetch":
			if r.pos++; !r.take("first") && !r.take("next") {
				return false
			}
			if r.at(r.pos).kind != numberToken {
				return false
			}
			if r.pos++; !r.take("rows") && !r.take("row") || !r.take("only") {
				return false
			}
		case w == "window":
			r.pos++
			for {
				if _, ok := r.name(); !ok || !r.take("as") || !r.brackets("") {
					return false
				}
				if !r.take(",") {
					break
				}
			}
		case w == "as":
			// A type or a name, which may be any word
			if r.pos++; !r.isName(r.pos) || slices.Contains(clauseWords, r.word(r.pos)) {
				return false
			}
			r.pos++
		case w == "from":
			between := r.word(r.pos-1) == "distinct" && (r.word(r.pos-2) == "is" || r.word(r.pos-2) == "not")
			if !between && !fromInside[function] {
				return false
			}
			r.pos++
		case w != "" && plainFunctions[w] && r.called() && (!r.mysql || !notInMySQL[w]):
			r.pos++
			if !r.brackets(w) {
				return false
			}
		case plainWords[w]:
			r.pos++
		case !r.common(r.pos) && !r.called() && (!r.valueBefore() || listed && r.lastName()):
			r.pos++
		default:
			return false
		}
	}
	return true
}

// nameAlone reports whether the brackets at i hold a name and nothing else, however many there are.
func (r *nameReader) nameAlone(i int) bool {
	for r.at(i).kind == symbolToken && r.at(i).text == "(" {
		i++
	}
	if !r.isName(i) {
		return false
	}
	for r.isName(i) && r.at(i+1).kind == symbolToken && r.at(i+1).text == "." {
		i += 2
	}
	return r.at(i+1).kind == symbolToken && r.at(i+1).text == ")"
}

// valueBefore reports whether the word being read follows a value, so that it is no column.
func (r *nameReader) valueBefore() bool {
	t, w := r.at(r.pos-1), r.word(r.pos-1)
	if t.kind == symbolToken {
		return t.text == ")"
	}
	return t.kind != wordToken || !plainWords[w] && !slices.Contains([]string{"select", "on", "from"}, w)
}

// lastName reports whether the word being read ends a column, as a name given to it without AS does.
func (r *nameReader) lastName() bool {
	t, w := r.at(r.pos+1), r.word(r.pos+1)
	return r.pos+1 >= len(r.toks) || w == "from" || t.kind == symbolToken && (t.text == "," || t.text == ")" || t.text == ";")
}

// brackets reads a query or an expression with the brackets around it.
func (r *nameReader) brackets(function string) bool {
	if !r.take("(") {
		return false
	}
	if r.word(r.pos) == "select" {
		return r.query() && r.take(")")
	}
	return r.words(function, nil) && r.take(")")
}
