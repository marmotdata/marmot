package sensitivity

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The words that mark data as sensitive. Marmot has no formal classification, so this reads what the catalogue says: tags and glossary terms (PII, confidential and the like), and table and column names and descriptions (email, salary, a customers table). Everything here is deterministic and errs towards sensitive. To recognise more, add words to the lists below.

// sensitiveLabels are tags, glossary terms and words in a description that mark data as sensitive. Each entry is a sequence of words.
var sensitiveLabels = wordLists(
	"pii", "personal data", "personal information", "personally identifiable", "sensitive", "confidential",
	"restricted", "secret", "gdpr", "phi", "pci", "private", "special category",
	"hipaa", "dsgvo", "rgpd", "vertraulich", "confidencial", "confidentiel", "confidentielle", "confidenziale", "vertrouwelijk",
	"personenbezogene daten", "personenbezogenen daten", "datos personales", "donnees personnelles", "dati personali", "persoonsgegevens", "dados pessoais",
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
	"remuneration", "payslip", "payslips", "gross pay", "take home pay", "forename", "middle name", "next of kin", "emergency contact",
	"ethnicity", "marital status", "sexual orientation", "blood group", "blood type", "passwords", "passphrase", "passcode",
)

// sensitiveNames are further words that mark a column by its name alone, because in a description they often mean something else, as in compensation for a late delivery. They are written without accents, see words.
var sensitiveNames = wordLists(
	"base pay", "basic pay", "net pay", "annual pay", "monthly pay", "weekly pay", "hourly pay", "overtime pay", "employee pay", "emp pay", "staff pay", "ytd pay",
	"pay rate", "rate of pay", "pay grade", "pay band", "pay scale", "pay amount", "take home", "compensation", "severance", "stipend",
	"annual income", "household income", "gross earnings", "ytd earnings", "annual bonus", "yearly bonus", "bonus amount",
	"tel", "telno", "cell number", "cell no", "contact name", "contact person", "contact number", "contact no", "contact details", "contact info", "msisdn", "whatsapp",
	"postal code", "post code", "home addr", "billing addr", "shipping addr", "addr line", "addr 1", "addr 2", "street name", "street line", "street number",
	"fname", "lname", "employee name", "emp name", "patient name", "spouse name", "parent name", "guardian name", "citizenship", "immigration", "hiv", "pregnancy", "pregnant", "absence reason", "dismissal reason", "skin color", "skin colour", "first nm", "last nm", "yob", "nationality", "religion", "disability", "sick", "allergies", "medication",
	"national id", "nhs number", "ni number", "drivers license", "drivers licence", "driving license", "driver licence",
	"bank acct", "routing number", "credit score", "pwd", "pin code",
	// As old databases write them, without a break
	"basesalary", "annualsalary", "grosspay", "netpay", "phonenumber", "phoneno", "mobileno", "cellphone", "homephone", "workphone",
	"emailaddress", "homeaddress", "ipaddress", "postalcode", "accountnumber", "cardnumber",
	// Spanish
	"salario", "salarios", "sueldo", "sueldos", "nomina", "remuneracion", "correo", "telefono", "telefonos", "movil", "celular", "domicilio", "codigo postal",
	"apellido", "apellidos", "nacimiento", "nombre completo", "estado civil", "nacionalidad", "dni", "pasaporte", "alergias", "contrasena", "seguridad social", "cuenta bancaria", "numero cuenta", "numero de cuenta", "numero tarjeta",
	// German
	"gehalt", "bruttogehalt", "nettogehalt", "grundgehalt", "monatsgehalt", "jahresgehalt", "lohn", "bruttolohn", "nettolohn", "stundenlohn",
	"telefon", "telefonnummer", "handynummer", "mobilnummer", "strasse", "hausnummer", "plz", "postleitzahl", "privatadresse",
	"vorname", "nachname", "geburtsdatum", "geburtstag", "geburtsort", "familienstand", "reisepassnummer", "krankenversicherungsnummer", "diagnose", "passwort", "kennwort", "kontonummer", "steuer id", "sozialversicherungsnummer",
	// French
	"salaire", "salaires", "paie", "courriel", "adresse mail", "code postal", "prenom", "nom famille", "nom de famille", "nom complet", "naissance", "nationalite", "passeport", "situation familiale",
	"securite sociale", "mot de passe", "carte bancaire", "compte bancaire",
	// Portuguese
	"remuneracao", "folha pagamento", "telefone", "telefones", "cep", "sobrenome", "nome completo", "nascimento", "nacionalidade", "cpf", "passaporte", "senha", "conta bancaria", "numero cartao",
)

// wholeNames mark a column only when they are all of its name, since pay_method, street_lighting and direccion_almacen are something else.
var wholeNames = []string{"pay", "street", "mail", "direccion", "anschrift", "adresse", "endereco"}

// personTables are words in a table's name that make it about people: selecting any column from one is reading about people.
var personTables = wordLists(
	"customer", "customers", "user", "users", "person", "persons", "people", "member", "members",
	"employee", "employees", "patient", "patients", "contact", "contacts", "subscriber", "subscribers",
)

// personTablesAtEnd make a table about people only as the last word of its name, since staff_incidents and client_configs are not.
var personTablesAtEnd = wordLists(
	"staff", "personnel", "emp", "emps", "cust", "payroll", "payslips", "salary", "salaries", "wages",
	"clients", "leads", "guest", "guests", "candidate", "candidates", "applicant", "applicants", "contractor", "contractors", "drivers", "passenger", "passengers",
	"student", "students", "pupil", "pupils", "teachers", "nurses", "guardians", "residents", "donor", "donors", "volunteer", "volunteers", "beneficiaries",
	// Spanish, German, French and Portuguese
	"clientes", "empleados", "trabajadores", "usuarios", "pacientes", "personas", "alumnos", "estudiantes", "candidatos", "contactos",
	"kunde", "kunden", "mitarbeiter", "angestellte", "benutzer", "nutzer", "patienten", "personen", "mitglieder", "bewerber", "schueler",
	"employes", "utilisateurs", "personnes", "abonnes", "membres", "eleves", "etudiants", "candidats", "benevoles",
	"funcionarios", "empregados", "colaboradores", "estudantes", "pessoas", "alunos", "contatos", "membros",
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

// unaccented writes letters as the lists above have them.
var unaccented = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ç", "c", "é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i", "î", "i", "ï", "i", "ñ", "n",
	"ó", "o", "ô", "o", "õ", "o", "ú", "u", "ù", "u", "û", "u", "ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")

// words splits an identifier or a phrase into lower case words without accents: on anything that is not a letter or digit, between a lower case letter and an upper case one and between a letter and a digit, so first_name, firstName and "First name" all read as first, name, and phone1 as phone, 1.
func words(s string) []string {
	var (
		out  []string
		cur  []rune
		prev rune
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, unaccented.Replace(strings.ToLower(string(cur))))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(prev), unicode.IsDigit(r) != unicode.IsDigit(prev):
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

// Words splits a name as this package reads it.
func Words(name string) []string { return words(name) }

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
func isAggregate(name string) bool { return meaningOf(name).aggregate }

// sensitiveColumnName reports whether a column's name says it holds a sensitive value.
func sensitiveColumnName(name string) bool {
	return sensitiveColumnWord(name) != ""
}

// sensitiveText reports whether free text (a description) mentions sensitive data, by label or by the kind of field.
func sensitiveText(text string) bool {
	return saysSensitive(text) || matchList(words(text), sensitiveColumns) != ""
}

// sensitiveLabel reports whether a tag or a glossary term marks data as sensitive.
func sensitiveLabel(label string) bool { return saysSensitive(label) }

// Protects reports whether a tag or a glossary term keeps the data it is on from a model that may not have sensitive data.
func Protects(label string) bool { return sensitiveLabel(label) }

// notToBeShared finds the instruction, at the start of what is said or after a sign or a please. Two rows that do not share a number are something else.
var notToBeShared = regexp.MustCompile(`(?i)(?:^|please|[-–—.,!?:;\n(])[\s"'*_-]*(?:(?:do[\s_-]*not|don['’]?t|never)[\s_-]*(?:share|distribute)|not[\s_-]*to[\s_-]*be[\s_-]*(?:shared|distributed))\b`)

// saysSensitive reports whether text has one of sensitiveLabels, but for the sentences that say the data is not so and nothing else, such as "Non-PII." or "No HIPAA data". No PII may leave this table is not one of them.
func saysSensitive(text string) bool {
	ws := words(text)
	if matchList(ws, sensitiveLabels) == "" {
		return notToBeShared.MatchString(text)
	}
	var left []string
	for sentence := range strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune(".!?;\n", r) }) {
		if said := words(sentence); !deniesSensitive(said) {
			left = append(left, said...)
		}
	}
	return matchList(left, sensitiveLabels) != "" || notToBeShared.MatchString(text)
}

func deniesSensitive(ws []string) bool {
	if len(ws) > 0 && slices.Contains([]string{"contains", "holds", "has"}, ws[0]) {
		ws = ws[1:]
	}
	if len(ws) < 2 || !slices.Contains([]string{"no", "not", "non"}, ws[0]) {
		return false
	}
	ws = ws[1:]
	is := func(ws []string) bool {
		return slices.ContainsFunc(sensitiveLabels, func(entry []string) bool { return slices.Equal(entry, ws) })
	}
	return is(ws) || ws[len(ws)-1] == "data" && is(ws[:len(ws)-1])
}

// personTable reports whether a table's name says it is about people.
func personTable(name string) bool {
	ws := words(name)
	return matchList(ws, personTables) != "" || len(ws) > 0 && matchList(ws[len(ws)-1:], personTablesAtEnd) != ""
}

// customerWords are the words of personTables that the main tables of a shop or a software firm have in their names, such as customer_orders and user_subscriptions.
var customerWords = strings.Fields(`customer customers user users member members contact contacts employee employees subscriber subscribers leads`)

// AboutPeople reports whether a table is about people, and whether nothing of it is to be read: closed is set where its name says so and also speaks of people of another kind or of something sensitive.
func (a Asset) AboutPeople() (people, closed bool) {
	if a.notPeople || !personTable(a.Name) {
		return a.HoldsPeople(), false
	}
	rest := strings.Join(slices.DeleteFunc(words(a.Name), func(w string) bool { return slices.Contains(customerWords, w) }), " ")
	return true, personTable(rest) || sensitiveColumnName(rest)
}

// Column is one column of a catalogued table.
type Column struct {
	// Name is the column's name, a nested field's with the names above it, such as customer.email.
	Name        string
	Description string
	// Type is what its source calls the column's type, such as "timestamp with time zone". Empty when the schema does not say.
	Type string
	// Labels are its tags, the names of its glossary terms and what people marked it as.
	Labels []string
}

// SchemaColumns are the columns an asset's schema lists, by name.
func SchemaColumns(schema map[string]string) []Column { return schemaColumns(schema) }

// schemaColumns reads the columns from an asset's schema: SQL column lists (column_name, comment), dbt-style lists (name, description, tags), Avro-style records (fields) and JSON Schema properties, each with the fields nested in them. What does not parse is skipped.
func schemaColumns(schema map[string]string) []Column {
	var out []Column
	for key, raw := range schema {
		var doc any
		if json.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		out = appendColumns(out, "", doc)
		if _, word := doc.(string); !word && !asset.OneType(raw) {
			out = appendReferred(out, asset.FieldsOf(key, raw).List)
		}
	}
	slices.SortStableFunc(out, func(a, b Column) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// appendReferred adds the fields that a schema reaches through a reference, the name of a type or a part it is made of, and what is said of a field there.
func appendReferred(out []Column, fields []asset.Field) []Column {
	have := map[string][]Column{}
	for _, c := range out {
		name := asset.FieldPath(c.Name)
		have[name] = append(have[name], c)
	}
	for _, f := range fields {
		known := have[f.Name]
		for i, said := range f.Said {
			c := describedColumn(f.Name, said)
			news := c.Description != "" && !slices.ContainsFunc(known, func(k Column) bool { return k.Description == c.Description }) ||
				slices.ContainsFunc(c.Labels, func(l string) bool {
					return !slices.ContainsFunc(known, func(k Column) bool { return slices.Contains(k.Labels, l) })
				})
			if len(known) > 0 && !news {
				continue
			}
			if i > 0 || c.Type == "" {
				c.Type = f.Column.Type
			}
			known = append(known, c)
			out = append(out, c)
		}
		have[f.Name] = known
	}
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
			switch inner := d[key].(type) {
			case map[string]any:
				out = appendColumns(out, above, inner)
			case []any:
				// The kinds a union is made of have names that are no field's
				for _, one := range inner {
					out = appendColumns(out, above, one)
				}
			}
		}
	}
	return out
}

func appendColumn(out []Column, name string, c map[string]any) []Column {
	return appendColumns(append(out, describedColumn(name, c)), name+".", c)
}

func describedColumn(name string, c map[string]any) Column {
	col := Column{Name: name, Description: firstString(c, "description", "comment", "doc"), Type: firstString(c, "data_type", "column_type", "type")}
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
	return col
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
