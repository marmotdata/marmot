package sensitivity

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// Asset is what the catalogue says of a table or a knowledge entry.
type Asset struct {
	MRN         string
	Name        string
	Description string
	// Database and Schema are the names of those a table is in, as its source writes them, empty when the catalogue does not know them. An MRN has them in small letters.
	Database, Schema string
	// Collation is how a database compares text and names, for one that says so.
	Collation string
	Tags      []string
	Terms     []string
	// Columns are those the schema lists, empty when the catalogue does not know them.
	Columns []Column
	// Marked are columns with what people marked on them, whether or not the schema still lists them.
	Marked []Column
	// who is set by judged.
	who *lazily
	// notPeople is set by Heed.
	notPeople bool
	// byName is set by Describe where the plugin's own sentence is sensitive for the asset's name alone, lifts where Heed may take that sentence out, and unnamed is the description without it.
	byName, lifts bool
	unnamed       string
}

// Lookup reads assets from the catalogue.
type Lookup interface {
	// Asset returns nil without an error for an MRN that is not catalogued.
	Asset(ctx context.Context, mrn string) (*Asset, error)
}

// Settings tells what a data query source is set up with. A Lookup that is one too lets the classifier trust a table name without its database.
type Settings interface {
	// Setting reports false for a source it does not know.
	Setting(ctx context.Context, source, key string) (string, bool)
}

func (c *classifier) setting(ctx context.Context, source, key string) (string, bool) {
	if s, ok := c.catalog.(Settings); ok {
		return s.Setting(ctx, source, key)
	}
	return "", false
}

// NewClassifier returns a Classifier that judges by names, tags, glossary terms and descriptions. It does not look at values.
func NewClassifier(catalog Lookup) Classifier {
	return &classifier{catalog: catalog, logged: &sync.Map{}}
}

type classifier struct {
	catalog Lookup
	// logged are the doubts already logged, since a conversation is judged again at each turn.
	logged *sync.Map
}

// once is the classifier with a catalogue that reads each asset a single time, for what is made of several.
func (c *classifier) once() *classifier {
	if _, ok := c.catalog.(*readOnce); ok || c.catalog == nil {
		return c
	}
	return &classifier{catalog: &readOnce{classifier: c, read: map[string]*Asset{}}, logged: c.logged}
}

type readOnce struct {
	*classifier
	read map[string]*Asset
}

func (r *readOnce) Asset(ctx context.Context, mrn string) (*Asset, error) {
	if a, ok := r.read[mrn]; ok {
		return a, nil
	}
	a, err := r.catalog.Asset(ctx, mrn)
	if err == nil {
		r.read[mrn] = a
	}
	return a, err
}

func (r *readOnce) Setting(ctx context.Context, source, key string) (string, bool) {
	return r.setting(ctx, source, key)
}

// logDoubt says once which word of a query Marmot could not place. The query itself can hold values, so it is left out.
func (c *classifier) logDoubt(source string, d doubt) {
	if _, before := c.logged.LoadOrStore([2]string{source, d.word}, true); !before {
		log.Info().Str("source", source).Str("word", d.word).Bool("spelling", d.spelling).Msg("Could not tell which tables a query reads, so its result counts as sensitive")
	}
}

func (c *classifier) Classify(ctx context.Context, o Origin) Held {
	if len(o.Beside) > 0 {
		c = c.once()
	}
	h := c.classify(ctx, o)
	if o.Address {
		h = h.With(Held{Class: UntracedText, Why: "Read text that holds an email address"})
	}
	for _, b := range o.Beside {
		h = h.With(c.Classify(ctx, b))
	}
	h.Class = h.Class.Known()
	h.Why = oneLine(h.Why)
	return h
}

func (c *classifier) classify(ctx context.Context, o Origin) Held {
	switch o.Kind {
	case Marmot, Person:
		return Held{Class: Clean}
	case Catalog:
		if c.catalog == nil || !o.IsCard() {
			return Held{Class: Clean}
		}
		return c.card(ctx, o)
	case Rows:
		return c.rows(ctx, o)
	case Knowledge:
		return c.knowledge(ctx, o)
	case Record:
		return record(o)
	case Derived:
		h := o.From
		if h.Why == "" && h.Class.Known() != Clean {
			h.Why = "Used text a model wrote where Marmot has no record of what it had read"
		}
		return h
	case Untraced:
	}
	return Held{Class: UntracedText, Why: cmp.Or(o.From.Why, "Used text Marmot cannot trace to its catalog")}
}

// rows judges what a query returned. Every table it read is looked at, because a sensitive one counts for more than one that cannot be traced. A result that is certain to be only counts and the like is clean when every table is catalogued, whatever they hold.
func (c *classifier) rows(ctx context.Context, o Origin) Held {
	on := ""
	if o.Source != "" {
		on = " on " + o.Source
	}
	untraced := Held{Class: UntracedText, Why: "Ran a query" + on + " that could not be traced to catalogued tables"}
	held := Held{Class: Clean}
	if len(o.MRNs) == 0 {
		held = untraced
	}
	var tables []Asset
	for _, mrn := range slices.Compact(slices.Sorted(slices.Values(o.MRNs))) {
		// The whole source stands in for tables the query's plan did not name
		if isSource(mrn) {
			held = held.With(untraced)
			continue
		}
		a, failed := c.lookup(ctx, mrn)
		switch {
		case failed != nil:
			return *failed
		case a == nil:
			held = held.With(Held{Class: UntracedText, Why: "Read " + mrn + ", which is not in the catalog"})
			continue
		}
		tables = append(tables, *a)
	}
	counted := slices.Clone(tables)
	for i, a := range counted {
		if isView(a.MRN) {
			// What is under it may be marked and not listed, so it can be counted and no more
			counted[i].Tags = append(slices.Clone(a.Tags), "confidential")
		}
	}
	var named []Asset
	for _, id := range slices.Compact(slices.Sorted(slices.Values(o.MRNs))) {
		t := Asset{MRN: id}
		if i := slices.IndexFunc(tables, func(a Asset) bool { return a.MRN == id }); i >= 0 {
			t = tables[i]
			t.MRN, t.Collation = id, c.collation(ctx, id)
		}
		named = append(named, t)
	}
	// A plan can leave out a table that the query reads all the same, and what is marked on that one would go unseen.
	setting := func(key string) (string, bool) { return c.setting(ctx, o.Source, key) }
	unsure, aliases, whole := namesIn(o.Statement, named, setting, false)
	if slices.ContainsFunc(named, dotsIntoColumns) {
		aliases = nil
	}
	if held.Class == Clean && onlyCounts(o.Statement, o.Columns, counted) {
		for i := range counted {
			counted[i].Tags = []string{"confidential"}
		}
		// A count alone gives no more than a number whatever it reads. A group gives values, but to hold it back for the spelling of a name would get in the way of what people ask every day.
		if inGroups := doubtOfNames(o.Statement, named, setting, true); inGroups == nil || inGroups.spelling || onlyCounts(o.Statement, o.Columns, counted) {
			return held
		}
	}
	if len(o.MRNs) > 0 && !slices.ContainsFunc(o.MRNs, isSource) && unsure != nil {
		c.logDoubt(o.Source, *unsure)
		held = Held{Class: Sensitive, Why: "Ran a query" + on + " that may read a table Marmot could not check"}
	}
	for _, a := range tables {
		if why := sensitiveRead(a, o.Statement, o.Columns, slices.Contains(whole, a.MRN)); why != "" {
			return Held{Class: Sensitive, Why: why}
		}
		if len(a.Columns) == 0 && (len(o.Columns) == 0 || readsWhole(o.Statement, a)) {
			held = held.With(Held{Class: UntracedText, Why: "Read " + a.Name + ", whose columns are not in the catalog"})
		}
	}
	if held.Class == Clean {
		if word := unlistedColumn(o.Statement, tables, aliases); word != "" {
			return Held{Class: Sensitive, Why: "Ran a query" + on + " that names a column for " + word}
		}
	}
	// A result's own names count however little is known of its tables
	for _, name := range o.Columns {
		if word := sensitiveColumnWord(name); word != "" {
			return Held{Class: Sensitive, Why: "Ran a query" + on + " that returned a column named for " + word}
		}
	}
	return held
}

// ColumnsRead is the columns of a table that a statement or its result names, or all of them where it may read the whole of it. A column listed and marked comes twice.
func ColumnsRead(t Asset, statement string, resultColumns []string) []Column {
	return selectedColumns(slices.Concat(t.Columns, t.Marked), statement, resultColumns, readsWhole(statement, t))
}

// collation is that of the database a SQL Server table is in, or empty when it is not known.
func (c *classifier) collation(ctx context.Context, table string) string {
	m, err := mrn.ParseMRN(table)
	if err != nil || providerOf(table) != "sql-server" {
		return ""
	}
	m.Type, m.Name = "database", m.Path()[0]
	a, failed := c.lookup(ctx, m.String())
	if failed != nil || a == nil {
		return ""
	}
	return a.Collation
}

// isSource reports whether an MRN stands for a whole source.
func isSource(mrn string) bool {
	return mrn == "" || strings.HasPrefix(strings.ToLower(mrn), "mrn://source/")
}

// knowledge judges an entry by its own tags and glossary terms.
func (c *classifier) knowledge(ctx context.Context, o Origin) Held {
	held := Held{Class: Clean}
	if len(o.MRNs) == 0 {
		held = Held{Class: UntracedText, Why: "Read knowledge that could not be traced to an entry"}
	}
	for _, mrn := range o.MRNs {
		a, failed := c.lookup(ctx, mrn)
		switch {
		case failed != nil:
			return *failed
		case a == nil:
			held = held.With(Held{Class: UntracedText, Why: "Read knowledge that is not in the catalog"})
			continue
		}
		if why := labelled(*a); why != "" {
			return Held{Class: Sensitive, Why: why}
		}
	}
	return held
}

// record judges facts by the names of their fields. A field's name is not repeated, because in a map the names can be the data.
func record(o Origin) Held {
	if len(o.Fields) == 0 {
		return Held{Class: UntracedText, Why: "Used details without a record of what they are"}
	}
	for _, f := range o.Fields {
		if word := sensitiveColumnWord(f); word != "" {
			return Held{Class: Sensitive, Why: "Used details with a field named for " + word}
		}
	}
	return Held{Class: Clean}
}

// lookup reads an asset, or says what a failure to makes of the piece.
func (c *classifier) lookup(ctx context.Context, mrn string) (*Asset, *Held) {
	a, err := c.catalog.Asset(ctx, mrn)
	if err != nil {
		log.Warn().Err(err).Str("mrn", mrn).Msg("Could not read the catalog to tell whether data is sensitive, so it counts as sensitive")
		return nil, &Held{Class: Sensitive, Why: "Marmot could not read its catalog to check " + mrn}
	}
	if a != nil && a.Name == "" {
		a.Name = mrn
	}
	return a, nil
}

const maxWhy = 300

// oneLine keeps a reason to one line of a readable length, since names and tags are whatever someone called them.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxWhy {
		return string(r[:maxWhy]) + "…"
	}
	return s
}

// sensitiveColumnWord is the listed word that makes a column's name sensitive, or "". It is what a reason says of a name that did not come from the catalogue, since a query can name a column after a value.
func sensitiveColumnWord(name string) string { return meaningOf(name).sensitive }

// listedWord looks for it in a name and its words.
func listedWord(name string, ws []string) string {
	// Each part of a nested field is a name
	for part := range strings.SplitSeq(name, ".") {
		if whole := strings.Join(words(part), " "); slices.Contains(wholeNames, whole) {
			return whole
		}
	}
	return cmp.Or(matchList(ws, sensitiveColumns), matchList(ws, sensitiveNames))
}

// unlistedColumn is the word that makes a name in a statement sensitive, or "". A column can be in the database and not in the catalogue, which was read before it came or after it went, and an alias would hide it. Names of tables, names the statement gives with AS or WITH, and aliases of tables before a column that is known are not columns.
func unlistedColumn(statement string, tables []Asset, aliases []tableAlias) string {
	statement, _ = withoutComments(divided(statement, tables))
	toks, written, _ := strictTokens(statement)
	inDouble := slices.ContainsFunc(tables, stringsInDouble)
	is := func(i int, text string) bool {
		return i >= 0 && i < len(toks) && toks[i].text == text && toks[i].kind != quotedToken
	}
	// madeOf reports whether what stands before the AS at i uses name, as in round(salary) AS salary
	madeOf := func(i int, name string) bool {
		depth := 0
		for i--; i >= 0 && depth >= 0; i-- {
			switch {
			case toks[i].text == name:
				return true
			case is(i, ")"):
				depth++
			case is(i, "("):
				depth--
			case depth == 0 && (is(i, ",") || is(i, "select")):
				return false
			}
		}
		return false
	}
	// names are those that are no columns of a table, and columns those that may follow the alias of a query
	names := func() (given, columns []string) {
		for _, a := range tables {
			given = append(slices.Concat(given, tableNames(a)), pathOf(strings.ToLower(a.MRN))...)
			columns = append(columns, columnNamesOf(a)...)
		}
		for i, t := range toks {
			switch {
			case slices.ContainsFunc(aliases, func(a tableAlias) bool { return a.at == i }):
			case is(i-1, "with") || is(i+1, "as") && (is(i+2, "(") || is(i+2, "materialized") || is(i+2, "not")) || is(i-1, "as") && !madeOf(i-1, t.text):
				given, columns = append(given, t.text), append(columns, t.text)
			case is(i-1, ")") && t.kind == wordToken && (is(i+1, ",") || is(i+1, "from")) && !madeOf(i, t.text):
				// Named without AS
				columns = append(columns, t.text)
			}
		}
		return given, columns
	}
	given, columns := names()
	if slices.ContainsFunc(given, func(name string) bool { return sensitiveColumnWord(name) != "" }) {
		// Such a name hides a column of the same name anywhere in the statement, so no alias is let through as well
		aliases = nil
		given, columns = names()
	}
	for i, t := range toks {
		if slices.ContainsFunc(aliases, func(a tableAlias) bool { return a.names(toks, i, columns) }) {
			continue
		}
		if t.kind != wordToken && t.kind != quotedToken || slices.Contains(given, t.text) || inDouble && written[i][0] == '"' {
			continue
		}
		if word := sensitiveColumnWord(strings.Trim(written[i], "`\"")); word != "" {
			return word
		}
	}
	return ""
}

// stringsInDouble reports whether the source of an asset reads what is in double quotes as a string.
func stringsInDouble(a Asset) bool {
	return slices.Contains([]string{"mysql", "mariadb", "bigquery"}, providerOf(a.MRN))
}

// dotsIntoColumns reports whether a.b may be the field b of a column a, even beside a table with the alias a, as in ClickHouse, DuckDB and BigQuery. Only sources known to have no such thing are left out.
func dotsIntoColumns(a Asset) bool {
	return !slices.Contains([]string{"postgresql", "postgres", "timescale", "mysql", "mariadb", "sqlite"}, providerOf(a.MRN))
}

// tableNames is what a statement may call a table: the last part of its name and of its MRN, in lower case.
func tableNames(a Asset) []string {
	var out []string
	for _, n := range []string{a.Name, a.MRN} {
		n = strings.ToLower(n)
		if n = n[strings.LastIndexAny(n, "./")+1:]; n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// labelled says which of an asset's own tags or terms marks it as sensitive, or "".
func labelled(a Asset) string {
	for _, tag := range a.Tags {
		if sensitiveLabel(tag) {
			return "Read " + a.Name + ", tagged " + tag
		}
	}
	for _, term := range a.Terms {
		if sensitiveLabel(term) {
			return "Read " + a.Name + ", marked " + term
		}
	}
	return ""
}

// TextHeld reports whether an asset is marked as sensitive as a whole, by its tags, its terms or its description, so that what its documents say is not to be quoted.
func (a Asset) TextHeld() bool { return labelled(a) != "" || saysSensitive(a.Description) }

// ColumnHeld reports whether anything the catalogue says of a column, of one it is nested in or that is nested in it, or of the whole asset marks it as sensitive. One that is not among the asset's columns is held too, since what its schema says of it was not read, as in a document that is too long. What people wrote about such a column may quote what it holds.
func (a Asset) ColumnHeld(name string) bool {
	return sensitiveColumnName(name) || sensitiveText(a.Description) || a.held(name, func(c Column) bool { return sensitiveColumnName(c.Name) || markedSo(c) })
}

// ColumnMarked is ColumnHeld without what the names of columns and the subject of the table suggest: only a mark on the table counts, as a label or in its description, and what is said of the column.
func (a Asset) ColumnMarked(name string) bool { return a.held(name, markedSo) }

// NoteProtects reports whether what people noted of a column keeps it from a model that may not have sensitive data.
func NoteProtects(note string) bool { return sensitiveText(note) }

func markedSo(c Column) bool {
	return slices.ContainsFunc(c.Labels, sensitiveLabel) || sensitiveText(c.Description)
}

// held reports whether the whole asset is marked, by a label or by words such as confidential in its description, a column is not listed or is holds for it or for one nested with it.
func (a Asset) held(name string, is func(Column) bool) bool {
	if a.TextHeld() {
		return true
	}
	name = strings.ReplaceAll(name, "[]", "")
	if !slices.ContainsFunc(a.Columns, func(c Column) bool { return strings.EqualFold(strings.ReplaceAll(c.Name, "[]", ""), name) }) {
		return true
	}
	with := func(c Column) bool { return within(name, strings.ReplaceAll(c.Name, "[]", "")) && is(c) }
	return slices.ContainsFunc(a.Columns, with) || slices.ContainsFunc(a.Marked, with)
}

// ReadHeld reports whether a plain read of one column would not be clean: what holds the column, and a table that is about people by its name.
func (a Asset) ReadHeld(column string) bool {
	names := tableNames(a)
	return a.ColumnHeld(column) || len(names) == 0 || sensitiveRead(a, "SELECT "+column+" FROM "+names[0], []string{column}, false) != ""
}

// within reports whether two columns are one, or one is nested in the other, whatever their case.
func within(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return (len(a) == len(b) || b[len(a)] == '.') && strings.EqualFold(a, b[:len(a)])
}

// sensitiveRead says why a query's read of a table looks sensitive, such as "Read customers.email", or "" when it does not. whole says that the query is known to read every column.
func sensitiveRead(t Asset, statement string, resultColumns []string, whole bool) string {
	if why := labelled(t); why != "" {
		return why
	}
	if sensitiveText(t.Description) {
		return "Read " + t.Name + ", described as holding sensitive data"
	}
	selected := selectedColumns(slices.Concat(t.Columns, t.Marked), statement, resultColumns, whole || readsWhole(statement, t))
	for _, c := range selected {
		switch {
		case sensitiveColumnName(c.Name):
			return "Read " + t.Name + "." + c.Name
		case slices.ContainsFunc(c.Labels, sensitiveLabel):
			return "Read " + t.Name + "." + c.Name + ", tagged sensitive"
		case sensitiveText(c.Description):
			return "Read " + t.Name + "." + c.Name + ", described as sensitive"
		}
	}
	// A column the result names that the schema does not list (an alias or an expression) is judged by its own name.
	for _, c := range resultColumns {
		if word := sensitiveColumnWord(c); word != "" {
			return "Read " + word + " from " + t.Name
		}
	}
	// With no columns to go by, an alias could hide one, so every name in the statement but the table's is judged
	if len(t.Columns) == 0 {
		own := tableNames(t)
		for _, id := range identifier.FindAllString(statement, -1) {
			if word := sensitiveColumnWord(id); word != "" && !slices.Contains(own, strings.ToLower(id)) {
				return "Read " + word + " from " + t.Name
			}
		}
	}
	if !t.namedForPeople() {
		for _, c := range selected {
			if t.tellsOnePerson(c) {
				why := "Read " + t.Name + "." + c.Name
				if who := t.people(); who.holds {
					why += ", because " + t.Name + who.because
				}
				return why
			}
		}
	} else {
		for _, c := range selected {
			if !isAggregate(c.Name) {
				return "Read " + t.Name + "." + c.Name
			}
		}
		// None of its columns that the catalogue lists, so one it does not
		if len(selected) == 0 && slices.ContainsFunc(resultColumns, func(c string) bool { return !isAggregate(c) }) {
			return "Read columns of " + t.Name
		}
	}
	return ""
}
