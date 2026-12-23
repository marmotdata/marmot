package sensitivity

import (
	"slices"
	"strings"
)

// A query is planned apart from its run, and a database leaves out of the plan what it can already tell gives no rows. This file finds the statements that name no table but those the plan named. It reads the whole statement against what SQL dialects share, and anything it cannot place, a function it does not know included, makes the statement uncertain. To allow more, teach it the word and never skip one it does not know.

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

var (
	// plainWords may stand in an expression or a clause, and no dialect reads a table after one.
	plainWords = wordSet(`and or not is null like ilike between true false unknown case when then else end escape collate similar to regexp rlike distinct all any some at time zone
		where group by order having limit offset window qualify asc desc nulls first last over partition rows range groups preceding following unbounded current row filter within exists div mod
		current_date current_time current_timestamp localtime localtimestamp sysdate interval year quarter month week day hour minute second years months weeks days hours minutes seconds
		date datetime timestamp timestamptz int integer bigint smallint numeric decimal real float double precision text varchar char character varying boolean bool json jsonb uuid without`)
	afterTables = wordSet("where group order having limit offset window qualify union intersect except minus")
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
		contains instr regexp_contains regexp_like positioncaseinsensitive`)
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
	// ctes are the names that WITH has given by now.
	ctes map[string]bool
	// raw is each token as the statement writes it, and written so each table.
	raw     []string
	written map[*Asset]string
}

// namesAll reports whether it is certain that a statement reads no table but those given by their MRNs.
func namesAll(statement string, mrns []string) bool {
	statement, plain := withoutComments(statement)
	toks, raw, ok := strictTokens(statement)
	if !plain || !ok {
		return false
	}
	r := &nameReader{countReader: countReader{toks: toks}, ctes: map[string]bool{}, raw: raw, written: map[*Asset]string{}}
	for _, mrn := range mrns {
		// A view's name says nothing of the tables under it
		if isView(mrn) {
			continue
		}
		r.assets = append(r.assets, Asset{MRN: mrn})
	}
	if r.take("with") && !r.with() || !r.query() {
		return false
	}
	r.take(";")
	return r.done()
}

// withoutComments takes out the comments from two dashes and a space to the end of the line, the only ones every dialect reads alike. It reports false when it cannot tell where a string ends.
func withoutComments(statement string) (string, bool) {
	if strings.Contains(statement, `\`) {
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
			line := strings.IndexAny(statement[i:], "\r\n")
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
		if !ok || r.next("(") && !r.columnNames() || !r.take("as") {
			return false
		}
		r.take("not")
		r.take("materialized")
		// The name means this query only from here on, and a table of that name within it
		if !r.take("(") || !r.query() || !r.take(")") {
			return false
		}
		r.ctes[name] = true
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
			if !r.take("select") || !r.words("", func(w string) bool { return w == "from" || setWords[w] }) || r.take("from") && !r.tables() {
				return false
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
		return r.take(")") && r.alias()
	}
	var path []string
	from := r.pos
	for {
		t := r.at(r.pos)
		if _, ok := r.name(); !ok {
			return false
		}
		if strings.HasPrefix(r.raw[r.pos-1], "`") {
			path = append(path, strings.Split(t.text, ".")...)
		} else {
			path = append(path, t.text)
		}
		if !r.take(".") {
			break
		}
	}
	if len(path) > 1 || !r.ctes[path[0]] {
		raw := strings.Join(r.raw[from:r.pos], "")
		var found *Asset
		for i := range r.assets {
			if namedBy(r.assets[i], path) {
				if found != nil {
					return false
				}
				found = &r.assets[i]
			}
		}
		// Written in two ways it may be two tables, one of which the plan left out
		if found == nil || r.written[found] != "" && r.written[found] != raw {
			return false
		}
		r.written[found] = raw
	}
	return r.alias()
}

// alias reads the name a table may be given, with names for its columns.
func (r *nameReader) alias() bool {
	as := r.take("as")
	if !r.isName(r.pos) || r.common(r.pos) {
		return !as && !r.next("(")
	}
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
		case w == "in":
			// Some dialects take a table's name after it
			if r.pos++; !r.next("(") {
				return false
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
		case w != "" && plainFunctions[w] && r.called():
			r.pos++
			if !r.brackets(w) {
				return false
			}
		case plainWords[w]:
			r.pos++
		case !r.common(r.pos) && !r.called() && (!r.valueBefore() || r.lastName()):
			r.pos++
		default:
			return false
		}
	}
	return true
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
