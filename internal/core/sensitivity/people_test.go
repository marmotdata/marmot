package sensitivity

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// textTable is a table whose columns are all text.
func textTable(name, columns string) Asset {
	a := Asset{MRN: "mrn://asset/table/postgresql/shop.public." + strings.ToLower(name), Name: name, Schema: "public", Database: "shop"}
	for c := range strings.SplitSeq(columns, " ") {
		a.Columns = append(a.Columns, Column{Name: c, Type: "text"})
	}
	return a
}

func TestATableIsAboutPeopleByItsColumnsInAnyLanguage(t *testing.T) {
	for name, columns := range map[string]string{
		// Whatever it is called
		"zz1": "id first_name city", "zz2": "id name date_of_birth", "zz3": "id login password", "zz4": "id name username", "zz7": "id 患者氏名",
		"zz8": "id imię nazwisko", "zz9": "id naam geboortedatum", "zz11": "id doğum_tarihi",
		// By its name alone
		"wateja": "id", "guests_abroad": "id embark_port dob", "klanten": "id naam", "anställda": "id status", "çalışanlar": "id status", "pracownicy": "id status", "tbl_utenti": "id status", "клиенты": "id status", "顧客": "id status", "T_顧客マスタ": "id 氏名", "Κλιεντ_πελάτες": "id",
		"ｅｍｐｌｏｙｅｅｓ": "id", "customеrs": "id", "employeeſ": "id",
	} {
		assert.True(t, textTable(name, columns).HoldsPeople(), "%s (%s)", name, columns)
	}
	for name, columns := range map[string]string{
		"butiker": "id namn adress telefon epost öppettider", "leveranciers": "id naam adres telefoon email btw_nummer", "suppliers": "id name address phone email contact tax_number", "produkty": "id nazwa cena", "店舗": "id 店舗名 住所 電話番号",
		"städte": "id name land", "größen": "id name", "заказы": "id status client", "devices": "id name mac login password", "servers": "host port username password", "животные": "id name breed birth_date", "tipo_usuario": "id nombre",
		"job_titles": "id name min_salary max_salary", "datasets": "id name owner", "kunden_import": "id customer_group_name", "drivers_versions": "id name driver", "stats": "id name birth_count", "christmas": "id name", "aufträge": "id status", "stranky": "id nazev url", "orders": "id status customer_name", "rechnungen": "nr kunde betrag", "oauth_client": "id name", "SMSрассылки": "id", "wetter": "id name birth_rate", "soubory": "id jmeno_souboru",
	} {
		assert.False(t, textTable(name, columns).HoldsPeople(), "%s (%s)", name, columns)
	}
}

func TestATableOfPeopleByItsColumnsIsHeldAsOneByItsName(t *testing.T) {
	people, things := textTable("zz1", "naam geboortedatum status"), textTable("zz2", "naam prijs status")
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{people.MRN: people, things.MRN: things}})
	class := func(a Asset, columns ...string) Class {
		return c.Classify(t.Context(), rows("SELECT "+strings.Join(columns, ", ")+" FROM "+a.Name, columns, a.MRN)).Class
	}
	grouped := func(a Asset, column string) Class {
		return c.Classify(t.Context(), rows("SELECT "+column+", count(*) FROM "+a.Name+" GROUP BY "+column, []string{column, "count"}, a.MRN)).Class
	}
	assert.Equal(t, []Class{Sensitive, Sensitive, Clean}, []Class{class(people, "naam"), grouped(people, "naam"), grouped(people, "status")})
	assert.Equal(t, []Class{Clean, Clean, Clean}, []Class{class(things, "naam"), grouped(things, "naam"), grouped(things, "status")})
	assert.Equal(t, "zz1.naam", PickedBy("SELECT count(*) FROM zz1 WHERE naam = 'x'", []Asset{people}))
	assert.Empty(t, PickedBy("SELECT count(*) FROM zz2 WHERE naam = 'x'", []Asset{things}))
}

func TestTheLettersOfASchemaAreCompared(t *testing.T) {
	a := tableOf("postgresql", "shop.größe.aufträge", "aufträge")
	a.Database, a.Schema = "shop", "größe"
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
	for from, want := range map[string]bool{`"größe"."aufträge"`: true, `"Größe"."aufträge"`: false, `"GRÖSSE"."aufträge"`: false, `"größe"."Aufträge"`: false} {
		got := c.Classify(t.Context(), rows(`SELECT count(*) FROM `+from, []string{"count"}, a.MRN)).Class
		assert.Equal(t, want, got == Clean, from)
	}
}

func TestAColumnThatNamesSomeoneIsHeldAndNotItsTable(t *testing.T) {
	for _, column := range []string{"customer_name", "nombre_del_cliente", "имя_клиента", "kunde", "consignee", "KUNDENNAME"} {
		a := textTable("orders", "id status "+column)
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
		if otherLetters(column) {
			assert.True(t, a.tellsOnePerson(a.Columns[2]), column)
			continue
		}
		assert.Equal(t, Clean, c.Classify(t.Context(), rows("SELECT status FROM orders", []string{"status"}, a.MRN)).Class, column)
		assert.Equal(t, Sensitive, c.Classify(t.Context(), rows("SELECT "+column+" FROM orders", []string{column}, a.MRN)).Class, column)
		assert.NotEmpty(t, PickedBy("SELECT count(*) FROM orders WHERE "+column+" = 'x'", []Asset{a}), column)
	}
}

func TestWhatTellsPeopleApartIsHeldInAnyLanguage(t *testing.T) {
	a := textTable("klanten", "achternaam pesel geboortedatum status")
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
	for column, want := range map[string]Class{"achternaam": Sensitive, "pesel": Sensitive, "geboortedatum": Sensitive, "status": Clean} {
		assert.Equal(t, want, c.Classify(t.Context(), rows("SELECT "+column+", count(*) FROM klanten GROUP BY "+column, []string{column, "count"}, a.MRN)).Class, column)
		assert.Equal(t, want == Clean, PickedBy("SELECT count(*) FROM klanten WHERE "+column+" = 'x'", []Asset{a}) == "", column)
	}
}

func TestATableOfManyColumnsIsJudgedOnce(t *testing.T) {
	var columns []string
	for i := range 2000 {
		columns = append(columns, fmt.Sprintf("other_%d_id", i))
	}
	a := textTable("zz1", strings.Join(columns, " "))
	began := time.Now()
	PickedBy("SELECT count(*) FROM zz1 WHERE x = 1", []Asset{a})
	a = judged([]Asset{a})[0]
	for _, c := range a.Columns {
		a.ReadHeld(c.Name)
	}
	assert.Less(t, time.Since(began), 10*time.Second)
}

func TestTextOfATableAboutPeopleIsTheirsWhateverItIsCalled(t *testing.T) {
	for table, columns := range map[string]string{
		"clientes": "nombre apodo observaciones", "personnes": "nom remarques", "pessoas": "nome apelido", "kunden": "kundenname bemerkung", "customers": "remarks moniker", "顧客": "remarks",
	} {
		a := textTable(table, columns+" status country city")
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
		grouped := func(column string) Class {
			return c.Classify(t.Context(), rows(`SELECT `+column+`, count(*) FROM public."`+table+`" GROUP BY `+column, []string{column, "count"}, a.MRN)).Class
		}
		for column := range strings.SplitSeq(columns, " ") {
			assert.Equal(t, Sensitive, grouped(column), "%s.%s", table, column)
			assert.NotEmpty(t, PickedBy(`SELECT count(*) FROM "`+table+`" WHERE `+column+` = 'x'`, []Asset{a}), "%s.%s", table, column)
		}
		for _, column := range []string{"status", "country", "city"} {
			assert.Equal(t, Clean, grouped(column), "%s.%s", table, column)
		}
	}
	// A number, a date and a table about things
	a := Asset{MRN: "mrn://asset/table/postgresql/shop.public.customers", Name: "customers", Columns: []Column{{Name: "visits", Type: "integer"}, {Name: "joined", Type: "date"}}}
	for _, c := range a.Columns {
		assert.False(t, a.tellsOnePerson(c), c.Name)
	}
	assert.False(t, textTable("orders", "remarks").tellsOnePerson(Column{Name: "remarks", Type: "text"}))
}

func TestMarksPeopleWriteInOtherWordsAreKnown(t *testing.T) {
	plain := textTable("orders", "status")
	for _, mark := range []string{"HIPAA", "DSGVO", "RGPD", "GDPR", "vertraulich", "Confidencial", "confidentiel", "confidenziale", "vertrouwelijk", "do not share", "do-not-share"} {
		tagged, termed, described, column, text := plain, plain, plain, plain, plain
		tagged.Tags, termed.Terms, described.Description = []string{mark}, []string{mark}, "Orders of the year. "+mark+"!"
		column.Columns = []Column{{Name: "status", Labels: []string{mark}}}
		text.Marked = []Column{{Name: "status", Description: mark}}
		for at, a := range []Asset{tagged, termed, described, column, text} {
			got := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows("SELECT status FROM orders", []string{"status"}, a.MRN))
			assert.Equal(t, Sensitive, got.Class, "%s at %d", mark, at)
		}
	}
}
