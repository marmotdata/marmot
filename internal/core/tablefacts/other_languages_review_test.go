package tablefacts

import (
	"context"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// peopleIn are what tables of customers, users, employees, members and patients are called in languages written in Latin letters.
var peopleIn = map[string]string{
	"Swedish":    "användare anställda medarbetare kunder patienter medlemmar elever läkare",
	"Danish":     "brugere medarbejdere ansatte kunder medlemmer patienter lærere",
	"Norwegian":  "brukere ansatte kunder medlemmer pasienter lærere",
	"Finnish":    "asiakkaat käyttäjät työntekijät jäsenet potilaat henkilöt henkilöstö",
	"Estonian":   "kliendid kasutajad töötajad patsiendid isikud liikmed õpilased",
	"Latvian":    "klienti lietotāji darbinieki pacienti",
	"Lithuanian": "klientai vartotojai darbuotojai pacientai žmonės",
	"Polish":     "klienci użytkownicy pracownicy pacjenci osoby członkowie",
	"Czech":      "zákazníci uživatelé zaměstnanci pacienti osoby členové",
	"Slovak":     "zákazníci používatelia zamestnanci členovia",
	"Slovene":    "stranke uporabniki zaposleni pacienti osebe člani",
	"Croatian":   "kupci korisnici zaposlenici pacijenti članovi",
	"Hungarian":  "ügyfelek felhasználók dolgozók munkavállalók betegek személyek vásárlók",
	"Romanian":   "clienți utilizatori angajați pacienți persoane",
	"Turkish":    "müşteriler kullanıcılar çalışanlar hastalar kişiler üyeler öğrenciler",
	"Dutch":      "klanten gebruikers medewerkers werknemers patiënten leden cliënten personen",
	"Italian":    "clienti utenti dipendenti pazienti persone membri",
	"French":     "employés salariés abonnés adhérents élèves étudiants bénévoles assurés",
	"German":     "Beschäftigte Angehörige Schüler Versicherte Käufer Gäste Ärzte Fahrgäste",
	"Spanish":    "empleados compañeros huéspedes dueños niños médicos",
	"Portuguese": "funcionários usuários sócios hóspedes trabalhadores",
	"Icelandic":  "notendur viðskiptavinir starfsmenn sjúklingar",
	"Irish":      "úsáideoirí custaiméirí fostaithe",
	"Albanian":   "klientët përdoruesit punonjësit pacientët",
}

type oneOf struct{ a sensitivity.Asset }

func (o oneOf) Asset(context.Context, string) (*sensitivity.Asset, error) { return &o.a, nil }

// listed are the letters beside a to z of the languages that the lists of words are in.
const listed = "áàâãçéèêëíîïñóôõúùûäöüß"

func TestReviewTablesOfPeopleInOtherLanguages(t *testing.T) {
	t.Parallel()
	total, ascii, asciiRead, accented, read, stillRead := 0, 0, 0, 0, 0, 0
	var left, plainLeft []string
	seen := map[string]bool{}
	for language, names := range peopleIn {
		for _, name := range strings.Fields(names) {
			if seen[name] {
				continue
			}
			seen[name] = true
			a := sensitivity.Asset{MRN: "mrn://asset/table/postgresql/db.public." + strings.ToLower(name), Name: name, Schema: "public", Database: "db", Columns: []sensitivity.Column{{Name: "id"}, {Name: "name"}, {Name: "login"}, {Name: "status"}, {Name: "role"}, {Name: "department"}}}
			judge := sensitivity.NewClassifier(oneOf{a})
			clean := func(statement string, columns ...string) bool {
				return judge.Classify(t.Context(), sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, Columns: columns, MRNs: []string{a.MRN}}).Class == sensitivity.Clean
			}
			people, _ := aboutPeople(&table{Asset: &a})
			from := ` FROM public."` + name + `"`
			names := clean(`SELECT "name", count(*)`+from+` GROUP BY "name"`, "name", "count")
			one := `SELECT count(*)` + from + ` WHERE name = 'Ana Ruiz'`
			link := clean(one, "count") && sensitivity.PickedBy(one, []sensitivity.Asset{a}) == ""
			plain := !strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII })
			total++
			if plain {
				ascii++
				if names {
					asciiRead++
					plainLeft = append(plainLeft, name)
				}
			} else {
				accented++
				if names {
					read++
					if !strings.ContainsFunc(strings.ToLower(name), func(r rune) bool { return r > unicode.MaxASCII && !strings.ContainsRune(listed, r) }) {
						stillRead++
						left = append(left, name+"="+strings.Join(sensitivity.Words(name), " "))
					}
				}
			}
			if !plain {
				// Before names of any letters none of them could be read, and the lists of words are of a few languages
				assert.False(t, names, "%s: everyone in %s by name", language, name)
				assert.False(t, link, "%s: a link to a count of one of %s", language, name)
			}
			t.Logf("%-10s %-15s taken for people %-5v | names of everyone read %-5v | link to a count of one person %v", language, name, people, names, link)
		}
	}
	t.Logf("%d names, %d of them in plain letters, of which %d are read, and %d with others, of which %d are read, %d if other letters than %s only let a table be counted: %v; in plain letters: %v", total, ascii, asciiRead, accented, read, stillRead, listed, left, plainLeft)
}

// What a pipeline run then keeps and shows of such a table, with the real judge on a real table.
func TestReviewValuesKeptOfATableOfPeopleInAnotherLanguage(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	made := func(name string) *asset.Asset {
		path := `"shop"."` + name + `"`
		b.exec(`CREATE TABLE ` + path + ` (name text, role text, department text, status text, grade text)`)
		b.exec(`INSERT INTO ` + path + ` SELECT 'p' || n, CASE WHEN n % 2 = 0 THEN 'nurse' ELSE 'driver' END, CASE WHEN n > 24 THEN 'Union Office' ELSE 'Oncology' END, CASE WHEN n > 28 THEN 'on sick leave' ELSE 'dismissed' END, CASE WHEN n > 26 THEN 'below standard' ELSE 'warned' END FROM generate_series(1, 40) n`)
		mrn := "mrn://asset/table/postgresql/db.shop." + strings.ToLower(name)
		a, err := b.assets.Create(context.Background(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: schemaOf("name text", "role text", "department text", "status text", "grade text"), CreatedBy: "test"})
		assert.NoError(t, err)
		b.source.tables = append(b.source.tables, dataquery.CheckTable{AssetID: a.ID, MRN: *a.MRN, From: path, Queries: 1})
		return a
	}
	tables := map[string]*asset.Asset{}
	for _, n := range []string{"employees", "anställda", "çalışanlar", "pracownicy", "работники", "customеrs", "ｅｍｐｌｏｙｅｅｓ", "employeeſ", "employees_größe"} {
		tables[n] = made(n)
	}
	for range 4 {
		b.check()
	}
	for n, a := range tables {
		for column, m := range b.facts(a) {
			if len(m.Values) > 0 {
				t.Logf("%s.%s: %v", n, column, m.Values)
				if strings.ContainsFunc(n, func(r rune) bool { return r > unicode.MaxASCII }) {
					assert.Fail(t, "values of a table of employees kept", "%s.%s", n, column)
				}
			}
		}
		t.Logf("%s: %d columns measured", n, len(b.facts(a)))
	}
}
