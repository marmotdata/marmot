package sensitivity

import (
	"bytes"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
)

func TestDoubtOfSaysWhichWordItIs(t *testing.T) {
	open := []Asset{{MRN: "mrn://asset/table/mysql/shop.open", Name: "open"}}
	for statement, want := range map[string]*doubt{
		"SELECT v FROM shop.open":                               nil,
		"SELECT peek(v) FROM shop.open":                         {word: "peek"},
		"SELECT v FROM shop.open WHERE length(peek(v)) > 1":     {word: "peek"},
		"SELECT v FROM shop.open JOIN shop.other USING (id)":    {word: "other"},
		"SELECT v FROM shop.Open":                               {word: "open", spelling: true},
		"WITH W AS (SELECT v FROM shop.open) SELECT v FROM w":   {word: "w", spelling: true},
		"SELECT v FROM shop.Open WHERE peek(v)":                 {word: "peek"},
		`SELECT v FROM shop.open "ann@acme.com" "bob@acme.com"`: {},
		"SELECT v FROM shop.open WHERE v = 'it''s \\' peek":     {},
	} {
		assert.Equal(t, want, doubtOf(statement, open, unset), statement)
	}
}

func TestADoubtIsLoggedOnceWithoutTheQuery(t *testing.T) {
	var out bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = before })
	const table = "mrn://asset/table/postgresql/shop.public.open"
	c := openIn(table)
	for range 2 {
		assert.Equal(t, Sensitive, c.Classify(t.Context(), rows("SELECT v FROM open WHERE peek(v) = 'ann@acme.com'", []string{"v"}, table)).Class)
	}
	assert.Equal(t, 1, bytes.Count(out.Bytes(), []byte(`"word":"peek"`)), out.String())
	assert.NotContains(t, out.String(), "acme")
	assert.NotContains(t, out.String(), "SELECT")
}

// Measured on SQL Server 2022: none of these tells apart two names of three ASCII characters that differ in capitals.
func TestNamesAllTakesAnyCapitalsInMostCollations(t *testing.T) {
	for _, collation := range []string{"French_CI_AS", "Modern_Spanish_CI_AS", "Finnish_Swedish_CI_AS", "Polish_CI_AS", "Japanese_CI_AS", "Hungarian_Technical_CI_AS", "Bosnian_Cyrillic_100_CI_AS", "Albanian_CI_AS"} {
		stock := Asset{MRN: "mrn://asset/table/sql-server/shop.dbo.stock", Name: "Stock", Database: "shop", Schema: "dbo", Collation: collation}
		assert.True(t, openNamed("dbo.STOCK", stock, map[string]string{"database": "shop"}), collation)
	}
	for _, collation := range []string{"", "French_CS_AS", "Latin1_General_BIN2", "Welsh_100_CI_AS", "Bosnian_Latin_100_CI_AS", "SQL_Hungarian_CP1250_CI_AS"} {
		stock := Asset{MRN: "mrn://asset/table/sql-server/shop.dbo.stock", Name: "Stock", Database: "shop", Schema: "dbo", Collation: collation}
		assert.False(t, openNamed("dbo.STOCK", stock, map[string]string{"database": "shop"}), collation)
	}
}
