package tasks

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Telling sensitive data from the rest. A write its binding lets run without approval still waits for its approvers when anything the run read looks sensitive. Marmot has no formal classification, so this reads what the catalogue says: tags and glossary terms (PII, confidential and the like), and table and column names and descriptions (email, salary, a customers table). Everything here is deterministic and errs towards asking: a match means approval, and so does anything that cannot be traced to the catalogue. To recognise more, add words to the lists below.

// sensitiveLabels are tags, glossary terms and words in a description that mark data as sensitive. Each entry is a sequence of words.
var sensitiveLabels = wordLists(
	"pii", "personal data", "personal information", "personally identifiable", "sensitive", "confidential",
	"restricted", "secret", "gdpr", "phi", "pci", "private", "special category",
)

// sensitiveColumns are names, and words in descriptions, of fields that hold sensitive values. Each entry is a sequence of words; plurals are listed where a name would use them.
var sensitiveColumns = wordLists(
	"email", "emails", "e mail", "phone", "phones", "mobile", "telephone", "fax",
	"address", "addresses", "postcode", "zip code", "zipcode",
	"first name", "firstname", "last name", "lastname", "surname", "full name", "fullname", "given name", "family name", "maiden name",
	"dob", "date of birth", "birth", "birthday", "birthdate",
	"ssn", "social security", "national insurance", "nino", "passport", "tax id", "driving licence", "driver license",
	"salary", "salaries", "payroll", "wage", "wages",
	"card", "card number", "pan", "cvv", "iban", "account number", "bank account", "sort code",
	"password", "passwd", "token", "tokens", "secret", "secrets", "api key", "apikey", "private key", "credential", "credentials",
	"ip", "ip address",
	"health", "medical", "diagnosis",
)

// personTables are words in a table's name that make it about people: selecting any column from one is reading about people.
var personTables = wordLists(
	"customer", "customers", "user", "users", "person", "persons", "people", "member", "members",
	"employee", "employees", "patient", "patients", "contact", "contacts", "subscriber", "subscribers",
)

// aggregateSuffixes end a column name that counts or sums rather than holds a value: ip_address_count says how many, not which. Deliberately not "number", which ends account_number.
var aggregateSuffixes = []string{"count", "cnt", "total", "sum", "avg", "average", "min", "max"}

func wordLists(entries ...string) [][]string {
	out := make([][]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, strings.Fields(e))
	}
	return out
}

// words splits an identifier or a phrase into lower case words: on anything that is not a letter or digit, and between a lower case letter and an upper case one, so first_name, firstName and "First name" all read as first, name.
func words(s string) []string {
	var (
		out  []string
		cur  []rune
		prev rune
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(prev):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return out
}

// matchList returns the first entry of list found in ws as consecutive words, joined with spaces, or "".
func matchList(ws []string, list [][]string) string {
	for _, entry := range list {
		for i := 0; i+len(entry) <= len(ws); i++ {
			if slices.Equal(ws[i:i+len(entry)], entry) {
				return strings.Join(entry, " ")
			}
		}
	}
	return ""
}

// isAggregate reports whether a column name counts or sums: its last word is an aggregate's.
func isAggregate(name string) bool {
	ws := words(name)
	return len(ws) > 0 && slices.Contains(aggregateSuffixes, ws[len(ws)-1])
}

// sensitiveColumnName reports whether a column's name says it holds a sensitive value.
func sensitiveColumnName(name string) bool {
	return !isAggregate(name) && matchList(words(name), sensitiveColumns) != ""
}

// sensitiveText reports whether free text (a description) mentions sensitive data, by label or by the kind of field.
func sensitiveText(text string) bool {
	ws := words(text)
	return matchList(ws, sensitiveLabels) != "" || matchList(ws, sensitiveColumns) != ""
}

// sensitiveLabel reports whether a tag or a glossary term marks data as sensitive.
func sensitiveLabel(label string) bool {
	return matchList(words(label), sensitiveLabels) != ""
}

// personTable reports whether a table's name says it is about people.
func personTable(name string) bool {
	return matchList(words(name), personTables) != ""
}

// schemaColumn is one column as a plugin described it in an asset's schema.
type schemaColumn struct {
	Name        string
	Type        string
	Description string
	Tags        []string
}

// schemaColumns reads the columns from an asset's schema: SQL column lists (column_name, comment), dbt-style lists (name, description, tags) and JSON Schema properties. What does not parse is skipped.
func schemaColumns(schema map[string]string) []schemaColumn {
	var out []schemaColumn
	for _, raw := range schema {
		var list []map[string]any
		if json.Unmarshal([]byte(raw), &list) == nil {
			for _, item := range list {
				name := firstString(item, "column_name", "name")
				if name == "" {
					continue
				}
				c := schemaColumn{Name: name, Type: firstString(item, "data_type", "type"), Description: firstString(item, "description", "comment")}
				if tags, ok := item["tags"].([]any); ok {
					for _, t := range tags {
						if s, ok := t.(string); ok {
							c.Tags = append(c.Tags, s)
						}
					}
				}
				out = append(out, c)
			}
			continue
		}
		var obj struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if json.Unmarshal([]byte(raw), &obj) == nil {
			for name, p := range obj.Properties {
				out = append(out, schemaColumn{Name: name, Description: p.Description})
			}
		}
	}
	slices.SortFunc(out, func(a, b schemaColumn) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

var (
	// selectStar finds a query that selects every column: SELECT *, SELECT t.*, or *, among other columns.
	selectStar = regexp.MustCompile(`(?i)(\bselect\s+(distinct\s+)?|,\s*)([a-z0-9_"\x60]+\.)?\*`)
	identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// selectedColumns is which of a table's columns a query read: every one for a SELECT *, otherwise each whose name the statement or the result's columns mention.
func selectedColumns(cols []schemaColumn, statement string, resultColumns []string) []schemaColumn {
	if selectStar.MatchString(statement) {
		return cols
	}
	named := map[string]bool{}
	for _, id := range identifier.FindAllString(statement, -1) {
		named[strings.ToLower(id)] = true
	}
	for _, c := range resultColumns {
		named[strings.ToLower(c)] = true
	}
	var out []schemaColumn
	for _, c := range cols {
		if named[strings.ToLower(c.Name)] {
			out = append(out, c)
		}
	}
	return out
}

// tableRead is one catalogued table a query read, with what the catalogue says of it.
type tableRead struct {
	Name        string
	Description string
	Tags        []string
	Terms       []string
	Columns     []schemaColumn
}

// sensitiveRead says why a query's read of a table looks sensitive, such as "Read customers.email", or "" when it does not.
func sensitiveRead(t tableRead, statement string, resultColumns []string) string {
	for _, tag := range t.Tags {
		if sensitiveLabel(tag) {
			return "Read " + t.Name + ", tagged " + tag
		}
	}
	for _, term := range t.Terms {
		if sensitiveLabel(term) {
			return "Read " + t.Name + ", marked " + term
		}
	}
	if sensitiveText(t.Description) {
		return "Read " + t.Name + ", described as holding sensitive data"
	}
	selected := selectedColumns(t.Columns, statement, resultColumns)
	for _, c := range selected {
		switch {
		case sensitiveColumnName(c.Name):
			return "Read " + t.Name + "." + c.Name
		case slices.ContainsFunc(c.Tags, sensitiveLabel):
			return "Read " + t.Name + "." + c.Name + ", tagged sensitive"
		case sensitiveText(c.Description):
			return "Read " + t.Name + "." + c.Name + ", described as sensitive"
		}
	}
	// A column the result names that the schema does not list (an alias or an expression) is judged by its own name.
	for _, c := range resultColumns {
		if sensitiveColumnName(c) {
			return "Read " + c + " from " + t.Name
		}
	}
	if personTable(t.Name) {
		for _, c := range selected {
			if !isAggregate(c.Name) {
				return "Read " + t.Name + "." + c.Name
			}
		}
		if len(t.Columns) == 0 {
			for _, c := range resultColumns {
				if !isAggregate(c) {
					return "Read " + c + " from " + t.Name
				}
			}
		}
	}
	return ""
}
