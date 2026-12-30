// Package sqlguard decides whether a statement an agent wrote is a single read that changes nothing and reaches nothing outside the data it reads. It is a check before the query service's own controls, never instead of them: a source's read-only credential and planner stay the real limit.
package sqlguard

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxStatementBytes bounds a statement an agent may send.
const MaxStatementBytes = 20000

// readLeaders are the keywords a read statement can start with.
var readLeaders = map[string]bool{
	"SELECT": true, "WITH": true, "SHOW": true, "DESCRIBE": true,
	"DESC": true, "EXPLAIN": true, "VALUES": true, "TABLE": true,
}

// writeWords are keywords that only appear in statements that change
// something, lock something or run stored code. One of them anywhere
// outside a string, a comment or a quoted identifier refuses the
// statement, so a column that is really called "update" has to be quoted.
var writeWords = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "UPSERT": true,
	"DROP": true, "CREATE": true, "ALTER": true, "TRUNCATE": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "CALL": true, "EXEC": true, "EXECUTE": true,
	"COPY": true, "INTO": true, "VACUUM": true, "REFRESH": true, "ATTACH": true,
	"DETACH": true, "INSTALL": true, "EXPORT": true, "UNLOAD": true, "LOCK": true,
	"ANALYZE": true, "ANALYSE": true, "COMMIT": true, "ROLLBACK": true,
}

// sideEffectCalls are functions that change something, wait, or read
// beyond the caller's own data even inside a read-only transaction:
// signalling or reading other sessions, advisory locks that outlive the
// transaction, notifications, configuration, large objects, server files,
// remote connections and deliberate delays. They are refused when called.
var sideEffectCalls = map[string]bool{
	"PG_TERMINATE_BACKEND": true, "PG_CANCEL_BACKEND": true, "PG_RELOAD_CONF": true,
	"PG_SYNC_REPLICATION_SLOTS": true, "PG_PROMOTE": true, "PG_EXPORT_SNAPSHOT": true,
	"PG_START_BACKUP": true, "PG_STOP_BACKUP": true, "PG_STAT_FORCE_NEXT_FLUSH": true,
	"PG_STAT_STATEMENTS_RESET": true, "PG_IMPORT_SYSTEM_COLLATIONS": true, "PG_NEXTOID": true,
	"PG_STOP_MAKING_PINNED_OBJECTS": true, "PG_EXTENSION_CONFIG_DUMP": true,
	"GIN_CLEAN_PENDING_LIST": true, "LOWRITE": true, "PG_LOCK_STATUS": true,
	"PG_STAT_GET_ACTIVITY": true, "PG_STAT_GET_BACKEND_ACTIVITY": true,
	"PG_PREWARM": true, "PG_TRUNCATE_VISIBILITY_MAP": true, "PG_SET_STASHED_ADVICE": true,
	"PG_START_STASH_ADVICE_WORKER": true, "QUERY_EXPORT_TO_S3": true, "TABLE_IMPORT_FROM_S3": true,
	"PG_ROTATE_LOGFILE": true, "SET_CONFIG": true, "PG_NOTIFY": true,
	"TXID_CURRENT": true, "PG_CURRENT_XACT_ID": true, "PG_SLEEP": true,
	"PG_SLEEP_FOR": true, "PG_SLEEP_UNTIL": true, "DBLINK": true,
	"SLEEP": true, "BENCHMARK": true, "GET_LOCK": true,
	"RELEASE_LOCK": true, "LOAD_FILE": true, "NEXTVAL": true, "SETVAL": true,
	// Reaching other hosts or the server's files: the Postgres http
	// extension, ClickHouse's table functions and DuckDB's readers, which
	// take a URL. A statement that can fetch a URL can carry what it read
	// in that URL, so a read that reaches out is not a read.
	"HTTP": true, "HTTP_GET": true, "HTTP_POST": true, "HTTP_PUT": true, "HTTP_PATCH": true,
	"HTTP_DELETE": true, "HTTP_HEAD": true, "URL": true, "URLCLUSTER": true, "S3": true,
	"S3CLUSTER": true, "GCS": true, "HDFS": true, "AZUREBLOBSTORAGE": true, "REMOTE": true,
	"REMOTESECURE": true, "CLUSTER": true, "CLUSTERALLREPLICAS": true, "MYSQL": true,
	"POSTGRESQL": true, "MONGODB": true, "REDIS": true, "JDBC": true, "ODBC": true,
	"FILE": true, "EXECUTABLE": true, "READ_CSV": true, "READ_CSV_AUTO": true,
	"READ_PARQUET": true, "READ_JSON": true, "READ_JSON_AUTO": true, "READ_TEXT": true,
	"READ_BLOB": true, "GLOB": true,
}

// sideEffectPrefixes are families of such functions.
var sideEffectPrefixes = []string{"PG_ADVISORY", "PG_TRY_ADVISORY", "LO_", "PG_READ_", "PG_LS_", "PG_STAT_FILE", "PG_STAT_RESET",
	// PostgreSQL's replication, backups, log, statistics and upkeep. The logical ones also hand out the rows of any table
	"PG_CREATE_", "PG_COPY_", "PG_DROP_", "PG_LOGICAL_", "PG_REPLICATION_SLOT_", "PG_REPLICATION_ORIGIN_", "PG_BACKUP_", "PG_SWITCH_", "PG_WAL_REPLAY_",
	"PG_LOG_", "PG_RESTORE_", "PG_CLEAR_", "BINARY_UPGRADE_", "BRIN_SUMMARIZE_", "BRIN_DESUMMARIZE_",
	// Those that come with its extensions
	"DBLINK_", "HEAP_FORCE_", "PG_BUFFERCACHE_EVICT", "PG_BUFFERCACHE_MARK_DIRTY", "AUTOPREWARM_", "PG_FILE_",
}

// refusedSchemas hold only functions that act, of pg_cron and of Amazon's extensions. Their names alone, such as schedule and invoke, can be anybody's.
var refusedSchemas = map[string]bool{"CRON": true, "AWS_S3": true, "AWS_LAMBDA": true}

// textCalls are functions in PostgreSQL and its extensions that run SQL handed over as text, where no check of the statement sees it.
var textCalls = map[string]bool{"TS_STAT": true, "CONNECTBY": true, "XPATH_TABLE": true}

// textPrefixes are families of such functions.
var textPrefixes = []string{"QUERY_TO_XML", "CROSSTAB"}

// rewriteCall runs its second argument when it has only two. With three it runs nothing.
const rewriteCall = "TS_REWRITE"

func errTextCall(word string) error {
	return fmt.Errorf("%s is not allowed: it runs SQL given to it as text, so write that query itself instead", strings.ToLower(word))
}

func errSchema(schema string) error {
	return fmt.Errorf("the functions of %s are not allowed: they act beyond reading the source's data", strings.ToLower(schema))
}

func isTextCall(word string) bool {
	return textCalls[word] || slices.ContainsFunc(textPrefixes, func(p string) bool { return strings.HasPrefix(word, p) })
}

// sideEffectRelations are views that show other sessions' statements.
var sideEffectRelations = map[string]bool{"PG_STAT_ACTIVITY": true, "PG_LOCKS": true}

// isCall reports whether the word ending at i is followed by '(' after optional comments and whatever some dialect takes for a blank.
func isCall(s string, i int) bool {
	for i < len(s) {
		c, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += end + 4
		case strings.HasPrefix(s[i:], "--"), strings.HasPrefix(s[i:], "//"):
			end := strings.IndexAny(s[i:], "\r\n")
			if end < 0 {
				return false
			}
			i += end
		case c <= ' ' || c == 0x7f || c > unicode.MaxASCII && !inWord(c):
			i += size
		default:
			return c == '('
		}
	}
	return false
}

func inWord(c rune) bool { return unicode.In(c, unicode.L, unicode.M, unicode.N) }

// endsInWord reports whether what comes next would carry on a name.
func endsInWord(s string) bool {
	c, _ := utf8.DecodeLastRuneInString(s)
	return s != "" && (inWord(c) || c == '_' || c == '$')
}

// inOwnSchema reports whether before, which a quoted name follows, ends with a schema that is not the system's. With anything between the names it is not certain.
func inOwnSchema(before string) bool {
	schema, ok := strings.CutSuffix(before, ".")
	if !ok || schema == "" {
		return false
	}
	if q := schema[len(schema)-1]; q == '"' || q == '`' {
		schema = schema[:len(schema)-1]
		schema = schema[strings.LastIndexByte(schema, q)+1:]
	} else {
		schema = schema[strings.LastIndexFunc(schema, func(c rune) bool { return !inWord(c) && c != '_' && c != '$' })+1:]
		// Some dialects take a blank outside ASCII for a part of the name
		if c, _ := utf8.DecodeRuneInString(schema); c > unicode.MaxASCII && !inWord(c) {
			return false
		}
	}
	return schema != "" && upper(schema) != "PG_CATALOG"
}

// besideNumber is what may be words of their own in a word that a number runs into, as INTO is in 2.5E3INTO and 0x1INTO. It is in capitals.
func besideNumber(word string) []string {
	const longest = 64
	var out []string
	for i := 0; i < len(word); i++ {
		c := word[i]
		digit := c >= '0' && c <= '9' || c >= 'A' && c <= 'F'
		if !digit && c != '_' && c != 'L' && (i > 0 || c != 'X' && c != 'O') {
			break
		}
		if rest := word[i+1:]; c != '_' && rest != "" {
			out = append(out, rest[:min(len(rest), longest)])
		}
	}
	return out
}

func refusedCall(word string) bool {
	if sideEffectCalls[word] {
		return true
	}
	for _, p := range sideEffectPrefixes {
		if strings.HasPrefix(word, p) {
			return true
		}
	}
	return false
}

// CheckReadOnly reports why statement is not a single read-only statement,
// or nil when it looks like one.
//
// It is a lexical check, not a parser, and it is deliberately one-sided:
// wherever SQL dialects disagree about where a string or a comment ends,
// it refuses the statement instead of picking a reading. It cannot see
// side effects hidden behind a function call, so it is a second line of
// defence: the credentials a source queries with should be read-only too.
func CheckReadOnly(statement string) error {
	if err := check(statement, reading{}); err != nil {
		return err
	}
	// Each of these means one thing in some dialects and another in the rest, and an ordinary statement may hold it, so it has to be a read either way. A dialect that finds a quote or a comment without an end runs none of the statement.
	for _, other := range []struct {
		mark string
		as   reading
	}{
		{"//", reading{slashes: true}},
		{"[", reading{brackets: true}},
		{"'''", reading{triples: true}},
		{`"""`, reading{triples: true}},
	} {
		if !strings.Contains(statement, other.mark) {
			continue
		}
		if err := check(statement, other.as); err != nil && !errors.Is(err, errNoEnd) {
			return err
		}
	}
	return nil
}

// reading is what a dialect makes of the marks that dialects do not agree on.
type reading struct {
	// slashes begin a comment, in Snowflake, ClickHouse and Dremio. In DuckDB they divide.
	slashes bool
	// brackets quote a name, in SQL Server and SQLite. Elsewhere they hold an array or its index.
	brackets bool
	// triples are strings between three quotes, in BigQuery and Spanner.
	triples bool
}

// arguments are what stands in an open bracket.
type arguments struct {
	rewrite bool
	commas  int
}

// errNoEnd is a quote or a comment that nothing ends.
var errNoEnd = errors.New("the statement has an unterminated")

func check(statement string, r reading) error {
	s := strings.TrimSpace(statement)
	if s == "" {
		return errors.New("the statement is empty")
	}
	if len(s) > MaxStatementBytes {
		return fmt.Errorf("the statement is longer than %d bytes", MaxStatementBytes)
	}

	// REPLACE is a write statement in some dialects and a string function
	// in all of them. Only the call form, REPLACE(, is a read.
	errReplace := errors.New("only read statements are allowed, and this one contains REPLACE")
	var (
		first          string
		ended          bool // a semicolon has been seen
		pendingReplace bool // the last token was the word REPLACE
		rewrite        bool // the next bracket holds the arguments of rewriteCall
		open           []arguments
		name           string // the last token when it was a name
		before         string // the name before the last token, a dot
		schema         string // the name and the dot before the token at hand
	)
	// live is called for every token that is not whitespace or a comment.
	live := func(c byte) error {
		if ended {
			return errors.New("only one statement is allowed")
		}
		if pendingReplace && c != '(' {
			return errReplace
		}
		pendingReplace = false
		if c < ' ' || c == 0x7f {
			// A blank to some dialects, such as a form feed to PostgreSQL
			return nil
		}
		if c == '.' {
			before = name
		} else {
			schema, before = before, ""
		}
		name = ""
		return nil
	}

	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			// MySQL only starts a comment at "-- " with whitespace after it,
			// so anything else is refused rather than read two ways.
			if i+2 < len(s) && s[i+2] != ' ' && s[i+2] != '\t' && s[i+2] != '\n' && s[i+2] != '\r' {
				return errors.New("write comments as '-- ' with a space after the dashes")
			}
			end, err := lineEnd(s, i)
			if err != nil {
				return err
			}
			i = end
		case r.slashes && strings.HasPrefix(s[i:], "//"):
			end, err := lineEnd(s, i)
			if err != nil {
				return err
			}
			i = end
		case r.brackets && c == '[':
			if err := live(c); err != nil {
				return err
			}
			end, err := skipQuoted(s, i, ']', false)
			if err != nil {
				return err
			}
			i = end
		case r.triples && (strings.HasPrefix(s[i:], "'''") || strings.HasPrefix(s[i:], `"""`)):
			if err := live(c); err != nil {
				return err
			}
			end, err := skipTriple(s, i)
			if err != nil {
				return err
			}
			i = end
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end, err := skipBlockComment(s, i)
			if err != nil {
				return err
			}
			i = end
		case c == '\'' || c == '"' || c == '`':
			if err := live(c); err != nil {
				return err
			}
			// PostgreSQL's U&"pg!005fsleep" UESCAPE '!' spells a name that is not the one it holds
			if c == '"' && i > 1 && s[i-1] == '&' && (s[i-2] == 'u' || s[i-2] == 'U') && !endsInWord(s[:i-2]) {
				return errors.New("a name written with U& is not allowed")
			}
			end, err := skipQuoted(s, i, c, true)
			if err != nil {
				return err
			}
			if name := upper(s[i+1 : end-1]); c != '\'' && sideEffectRelations[name] && !inOwnSchema(s[:i]) {
				return fmt.Errorf("%s is not allowed: it acts beyond reading the source's data", strings.ToLower(name))
			}
			// A function can be called by its name in quotes, and some dialects write a character of one with a backslash
			if name := s[i+1 : end-1]; c != '\'' && isCall(s, end) && (strings.Contains(name, `\`) || refusedCall(upper(name))) {
				return errors.New("a function that acts beyond reading the source's data is not allowed, nor a backslash in the name of one")
			}
			if c != '\'' && isCall(s, end) {
				called := upper(s[i+1 : end-1])
				if isTextCall(called) {
					return errTextCall(called)
				}
				if refusedSchemas[schema] {
					return errSchema(schema)
				}
				rewrite = rewrite || called == rewriteCall
			}
			if c != '\'' {
				name = upper(s[i+1 : end-1])
			}
			i = end
		case c == '#':
			// A comment in MySQL and BigQuery, an operator in PostgreSQL.
			// Only the JSON path operators are let through.
			if i+1 >= len(s) || (s[i+1] != '>' && s[i+1] != '-') {
				return errors.New("'#' is not allowed: write comments with '--'")
			}
			if err := live(c); err != nil {
				return err
			}
			i += 2
		case c == '$':
			if err := live(c); err != nil {
				return err
			}
			if isDollarQuote(s, i) {
				return errors.New("dollar-quoted strings are not allowed: use single quotes")
			}
			i++
		case c == ';':
			ended = true
			i++
		case isWordStart(c):
			if err := live(c); err != nil {
				return err
			}
			start := i
			for i < len(s) && isWordPart(s[i]) {
				i++
			}
			word := upper(s[start:i])
			if strings.ContainsAny(word, "‘’“”") {
				// ClickHouse takes them for plain quotes
				return errors.New("write quotes as ' or \", not with the characters a word processor makes of them")
			}
			if (word == "Q" || word == "NQ") && i < len(s) && s[i] == '\'' && endsElsewhere(s, i) {
				return errors.New("q'...' strings are not allowed: use single quotes and double those inside")
			}
			if first == "" {
				first = word
				if !readLeaders[first] {
					return fmt.Errorf("only read statements are allowed, and this one starts with %s", first)
				}
			}
			// ClickHouse ends a word at a minus sign or a blank outside ASCII, where most dialects carry on
			parts := strings.FieldsFunc(word, func(r rune) bool { return r > unicode.MaxASCII && !inWord(r) })
			call := isCall(s, i)
			refuse := func(part string, last bool) error {
				if writeWords[part] {
					return fmt.Errorf("only read statements are allowed, and this one contains %s (quote it if it is a column or table name)", part)
				}
				if sideEffectRelations[part] || (last && call && refusedCall(part)) {
					return fmt.Errorf("%s is not allowed: it acts beyond reading the source's data", strings.ToLower(part))
				}
				if last && call && isTextCall(part) {
					return errTextCall(part)
				}
				if last && call && refusedSchemas[schema] {
					return errSchema(schema)
				}
				rewrite = rewrite || last && call && part == rewriteCall
				return nil
			}
			for n, part := range parts {
				if part[0] == '$' {
					return errors.New("'$' is not allowed after a blank outside ASCII")
				}
				if err := refuse(part, n == len(parts)-1); err != nil {
					return err
				}
			}
			var glued []string
			number := start > 0 && (isDigit(s[start-1]) || start > 1 && s[start-1] == '.' && isDigit(s[start-2]))
			for n, part := range parts {
				switch {
				case n == 0 && start > 0 && s[start-1] == '\\':
					// \N is NULL in MySQL
					glued = append(glued, part[1:])
					if isDigit(part[0]) {
						glued = append(append(glued, besideNumber(part)...), besideNumber(part[1:])...)
					}
				case n == 0 && number, isDigit(part[0]):
					// The second is for 0x
					glued = append(append(glued, besideNumber(part)...), besideNumber(part[1:])...)
				}
			}
			for _, part := range glued {
				if err := refuse(part, true); err != nil {
					return err
				}
			}
			if len(parts) > 0 {
				name = parts[len(parts)-1]
			}
			pendingReplace = len(parts) > 0 && parts[len(parts)-1] == "REPLACE"
		default:
			if err := live(c); err != nil {
				return err
			}
			switch c {
			case '(', '[', '{':
				open = append(open, arguments{rewrite: rewrite && c == '('})
				rewrite = rewrite && c != '('
			case ',':
				if len(open) > 0 {
					open[len(open)-1].commas++
				}
			case ')', ']', '}':
				if len(open) > 0 {
					if a := open[len(open)-1]; a.rewrite && a.commas < 2 {
						return errTextCall(rewriteCall)
					}
					open = open[:len(open)-1]
				}
			}
			i++
		}
	}
	if pendingReplace {
		return errReplace
	}
	if first == "" {
		return errors.New("the statement is empty")
	}
	return nil
}

// skipBlockComment returns the index after the block comment that starts
// at i.
func skipBlockComment(s string, i int) (int, error) {
	if i+2 < len(s) && (s[i+2] == '!' || strings.HasPrefix(s[i+2:], "M!")) {
		return 0, errors.New("executable comments are not allowed")
	}
	end := strings.Index(s[i+2:], "*/")
	if end < 0 {
		return 0, fmt.Errorf("%w comment", errNoEnd)
	}
	body := s[i+2 : i+2+end]
	if strings.Contains(body+"*", "/*") {
		// PostgreSQL nests block comments and other engines do not. The star of the end can be that of a start.
		return 0, errors.New("nested comments are not allowed")
	}
	if strings.HasPrefix(body, "+") && strings.ContainsAny(body, "'\"`-/#\\") {
		// Some dialects read a hint as code, where a string or another comment can hold its end
		return 0, errors.New("write a hint without quotes and comments in it")
	}
	return i + 2 + end + 2, nil
}

// lineEnd returns the index of the newline that ends the comment that starts at i, or the end of the statement. Some dialects end it at a carriage return too, and what else ends it is uncertain, so a comment with another line break in it is refused.
func lineEnd(s string, i int) (int, error) {
	end := strings.IndexByte(s[i:], '\n')
	if end < 0 {
		end = len(s) - i
	}
	comment := strings.TrimSuffix(s[i:i+end], "\r")
	if strings.ContainsFunc(comment, func(c rune) bool { return c != '\t' && unicode.In(c, unicode.Cc, unicode.Zl, unicode.Zp) }) {
		return 0, errors.New("end the line of a comment with a newline")
	}
	if strings.HasSuffix(comment, `\`) {
		// In Spark the comment goes on in the next line
		return 0, errors.New("end no comment with a backslash")
	}
	return i + end, nil
}

// skipTriple returns the index after the string between three quotes that starts at i.
func skipTriple(s string, i int) (int, error) {
	for j := i + 3; j < len(s); j++ {
		if s[j] == '\\' {
			j++
		} else if strings.HasPrefix(s[j:], s[i:i+3]) {
			return j + 3, nil
		}
	}
	return 0, fmt.Errorf("%w quote", errNoEnd)
}

// endsElsewhere reports whether Oracle ends the q'[...]' string whose first quote is at i in another place than a plain string ends.
func endsElsewhere(s string, i int) bool {
	open, size := utf8.DecodeRuneInString(s[i+1:])
	closing := string(open)
	if pair := strings.IndexRune("[]{}()<>", open); pair >= 0 && pair%2 == 0 {
		closing = "[]{}()<>"[pair+1 : pair+2]
	}
	from := min(i+1+size, len(s))
	end := strings.Index(s[from:], closing+"'")
	plain, err := skipQuoted(s, i, '\'', false)
	return end >= 0 && (err != nil || from+end+len(closing)+1 != plain)
}

// skipQuoted returns the index after the string or quoted identifier that
// starts at i and ends with quote. A doubled quote is the only escape it accepts, and strict refuses a backslash before the quote.
func skipQuoted(s string, i int, quote byte, strict bool) (int, error) {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if strict && j+1 < len(s) && s[j+1] == quote {
				// An escaped quote in MySQL and BigQuery, a backslash
				// followed by the end of the string everywhere else.
				return 0, fmt.Errorf("a backslash before %c is not allowed: double the quote instead", quote)
			}
		case quote:
			if j+1 < len(s) && s[j+1] == quote {
				j++
				continue
			}
			return j + 1, nil
		}
	}
	return 0, fmt.Errorf("%w quote", errNoEnd)
}

// isDollarQuote reports whether the '$' at i opens a PostgreSQL
// dollar-quoted string ($$ or $tag$), as opposed to a parameter like $1.
func isDollarQuote(s string, i int) bool {
	j := i + 1
	for j < len(s) && isWordPart(s[j]) && s[j] != '$' {
		j++
	}
	return j < len(s) && s[j] == '$'
}

// upper is a word in capitals, with the letters outside ASCII that some dialects take for one inside it.
func upper(word string) string { return strings.ToUpper(strings.ToLower(word)) }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordPart(c byte) bool {
	return isWordStart(c) || (c >= '0' && c <= '9') || c == '$'
}
