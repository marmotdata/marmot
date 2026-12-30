package unitycatalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCleanAddressesIn(t *testing.T) {
	for in, want := range map[string]string{
		"":                                             "",
		"a comment about u:p and a@b":                  "a comment about u:p and a@b",
		"db.public.*":                                  "db.public.*",
		"broker-1:9092,broker-2:9092":                  "broker-1:9092,broker-2:9092",
		"nginx:1.27@sha256:0a1b":                       "nginx:1.27@sha256:0a1b",
		"http://u:p4ss@h:9200/x?a=p4":                  "http://h:9200/x",
		"u:p4ss@h:9200":                                "h:9200",
		"http://u:p4ss@a:1,http://b:2":                 "http://a:1,http://b:2",
		"http://u:p4@a:1, http://p4@b":                 "http://a:1, http://b",
		"see (https://p4@h/x?t=p4).":                   "see (https://h/x).",
		`{"uri": "s3://b/k?sig=p4"}`:                   `{"uri": "s3://b/k"}`,
		"-- http://u:p4ss@h/x\nselect":                 "-- http://h/x\nselect",
		"jdbc:postgresql://h/db?password=p4ss":         "jdbc:postgresql://h/db",
		"jdbc:mysql://u:p4ss@h:3306/db":                "jdbc:mysql://h:3306/db",
		"jdbc:sqlserver://h:1433;password=p4ss;x=y":    "jdbc:sqlserver://h:1433",
		"jdbc:oracle:thin:u/p4ss@//h:1521/shop":        "jdbc:oracle:thin:@//h:1521/shop",
		"jdbc:oracle:thin:u/p4ss@tcps://h:2484/shop":   "jdbc:oracle:thin:@tcps://h:2484/shop",
		"from jdbc:oracle:thin:u/p4ss@h:1521:X daily":  "from jdbc:oracle:thin:@h:1521:X daily",
		"jdbc: see http://u:p4ss@h/x":                  "jdbc: see http://h/x",
		`jdbc:sqlserver://h\inst;password=p4ss`:        `jdbc:sqlserver://h\inst`,
		`"{\"uri\": \"http://u:p4ss@h/x\"}"`:           `"{\"uri\": \"http://h/x\"}"`,
		"jdbc:oracle:thin:u/p4 ss@h:1521:X":            "",
		`https://usr:12'p4@h/x`:                        "https://h/x",
		`https://usr:12"p4@h/x`:                        "https://h/x",
		`https://usr:12<p4@h/x`:                        "https://h/x",
		`https://usr:12",p4@h/x`:                       "https://h/x",
		`from https://usr:12'p4@h/x daily`:             "from https://h/x daily",
		`from jdbc:mysql://usr:12'p4@h/x daily`:        "from jdbc:mysql://h/x daily",
		`{"a":"http://h","owner":"ana@example.com"}`:   `{"a":"http://h","owner":"ana@example.com"}`,
		`<a href="http://h">ana@example.com</a>`:       `<a href="http://h">ana@example.com</a>`,
		`<http://h> and 'http://h/x'`:                  `<http://h> and 'http://h/x'`,
		"uses jdbc:postgresql, not odbc":               "uses jdbc:postgresql, not odbc",
		"jdbc:sqlite:/srv/shop.db":                     "jdbc:sqlite:/srv/shop.db",
		"jdbc:h2:mem:shop;PASSWORD=p4ss":               "",
		"user:ana@example.com":                         "user:ana@example.com",
		"serviceAccount:etl@p.iam.example.com":         "serviceAccount:etl@p.iam.example.com",
		"ana@example.com":                              "ana@example.com",
		"orders@v1":                                    "orders@v1",
		"team:orders/daily@v1":                         "team:orders/daily@v1",
		"@me/app":                                      "@me/app",
		"/srv/ana@home":                                "/srv/ana@home",
		"git@github.com:me/app.git":                    "git@github.com:me/app.git",
		"user:p4ss@h.example.com:5432":                 "h.example.com:5432",
		"u:p4ss@h.example.com/x@v1":                    "h.example.com/x@v1",
		"p4ss@h:5432":                                  "h:5432",
		"p4ss@h.example.com/x":                         "h.example.com/x",
		"//u:p4ss@h/x":                                 "//h/x",
		"u:p4/ss@h:5432":                               "",
		"u:p4/ss@h.example.com":                        "",
		"{protocol}://{host}/x and ${a:trim()}":        "{protocol}://{host}/x and ${a:trim()}",
		"http://${host:trim()}:9200/x?t=p4":            "http://${host:trim()}:9200/x",
		"http://u:p4 ss@h":                             "",
		"read http://u:p4/ss@h:1 and http://b":         "",
		"http://u:p4ss@a:1 and then http://u:p4 s@b:2": "",
	} {
		assert.Equal(t, want, cleanAddressesIn(in), "%q", in)
	}
}
