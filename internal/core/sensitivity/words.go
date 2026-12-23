package sensitivity

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

// The words that mark data as sensitive. Marmot has no formal classification, so this reads what the catalogue says: tags and glossary terms (PII, confidential and the like), and table and column names and descriptions (email, salary, a customers table). Everything here is deterministic and errs towards sensitive. To recognise more, add words to the lists below.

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

// aggregateSuffixes end a column name that counts or sums rather than holds a value: ip_address_count says how many, not which. Deliberately not "number", which ends account_number, nor "min" and "max", which are one of the values.
var aggregateSuffixes = []string{"count", "cnt", "total", "sum", "avg", "average"}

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
	ws := words(label)
	// "Not confidential" and "non-PII" say the opposite when nothing else is said
	if len(ws) > 1 && slices.Contains([]string{"not", "non"}, ws[0]) && matchList(ws[1:], sensitiveLabels) == strings.Join(ws[1:], " ") {
		return false
	}
	return matchList(ws, sensitiveLabels) != ""
}

// personTable reports whether a table's name says it is about people.
func personTable(name string) bool {
	return matchList(words(name), personTables) != ""
}

// Column is one column of a catalogued table.
type Column struct {
	// Name is the column's name, a nested field's with the names above it, such as customer.email.
	Name        string
	Description string
	// Labels are its tags, the names of its glossary terms and what people marked it as.
	Labels []string
}

// schemaColumns reads the columns from an asset's schema: SQL column lists (column_name, comment), dbt-style lists (name, description, tags), Avro-style records (fields) and JSON Schema properties, each with the fields nested in them. What does not parse is skipped.
func schemaColumns(schema map[string]string) []Column {
	var out []Column
	for _, raw := range schema {
		var doc any
		if json.Unmarshal([]byte(raw), &doc) == nil {
			out = appendColumns(out, "", doc)
		}
	}
	slices.SortStableFunc(out, func(a, b Column) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// appendColumns adds the columns doc describes: a list of them, or an object that holds them.
func appendColumns(out []Column, above string, doc any) []Column {
	switch d := doc.(type) {
	case []any:
		for _, item := range d {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if name := firstString(c, "column_name", "name"); name != "" {
				out = appendColumn(out, above+name, c)
			}
		}
	case map[string]any:
		if properties, ok := d["properties"].(map[string]any); ok {
			for name, p := range properties {
				c, _ := p.(map[string]any)
				out = appendColumn(out, above+name, c)
			}
		}
		for _, key := range []string{"fields", "columns"} {
			if list, ok := d[key].([]any); ok {
				out = appendColumns(out, above, list)
			}
		}
		// An array's items and an Avro type hold their fields one level down without a name of their own
		for _, key := range []string{"items", "type"} {
			switch d[key].(type) {
			case map[string]any, []any:
				out = appendColumns(out, above, d[key])
			}
		}
	}
	return out
}

func appendColumn(out []Column, name string, c map[string]any) []Column {
	col := Column{Name: name, Description: firstString(c, "description", "comment")}
	if tags, ok := c["tags"].([]any); ok {
		for _, t := range tags {
			if s, ok := t.(string); ok {
				col.Labels = append(col.Labels, s)
			}
		}
	}
	if c["pii"] == true {
		col.Labels = append(col.Labels, "pii")
	}
	return appendColumns(append(out, col), name+".", c)
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
