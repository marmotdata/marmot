package assistant

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// pastedShapes are the ways people paste a connection, §P standing for the password, §E for the same with percent signs and §B in base64.
var pastedShapes = []struct{ name, source, text string }{
	{"address", "postgres", "connect postgres://marmot:§P@db.internal:5433/shop"},
	{"address, encoded", "postgres", "connect postgres://marmot:§E@db.internal:5433/shop"},
	{"address in quotes", "postgres", `DATABASE_URL="postgres://marmot:§P@db.internal/shop"`},
	{"address without a user", "redis", "redis://:§P@db.internal:6379/0"},
	{"address with parameters", "postgres", "jdbc:postgresql://db.internal:5433/shop?user=marmot&password=§P&sslmode=require"},
	{"two addresses", "postgres", "old: postgres://marmot:Zebra91x@db1.internal/shop\nnew: postgres://marmot:§P@db.internal/shop"},
	{"two addresses in one line", "postgres", "postgres://marmot:§P@db.internal/shop,postgres://marmot:Zebra91x@db1.internal/shop"},
	{".env", "postgres", "DB_HOST=db.internal\nDB_USER=marmot\nDB_PASSWORD=§P\nDB_NAME=shop"},
	{".env in quotes", "postgres", "DB_HOST=db.internal\nDB_PASSWORD=\"§P\"\nDB_NAME=shop"},
	{".env, short name", "postgres", "DB_HOST=db.internal\nDB_PW=§P\nDB_NAME=shop"},
	{".env of a cloud", "s3", "AWS_ACCESS_KEY_ID=x\nAWS_SECRET_ACCESS_KEY=§P\nHOST=db.internal"},
	{"YAML", "postgres", "db:\n  host: db.internal\n  user: marmot\n  password: §P\n  name: shop"},
	{"YAML in quotes", "postgres", "db:\n  host: db.internal\n  password: '§P'\n  name: shop"},
	{"YAML over two lines", "postgres", "db:\n  host: db.internal\n  password: >-\n    §P\n  name: shop"},
	{"JSON", "postgres", `{"host":"db.internal","user":"marmot","password":"§P","database":"shop"}`},
	{"JSON with blanks", "postgres", "{\n  \"host\": \"db.internal\",\n  \"password\": \"§P\"\n}"},
	{"Docker Compose", "postgres", "services:\n  db.internal:\n    image: postgres\n    environment:\n      POSTGRES_USER: marmot\n      POSTGRES_PASSWORD: §P"},
	{"Docker Compose, a list", "postgres", "services:\n  db.internal:\n    environment:\n      - POSTGRES_USER=marmot\n      - POSTGRES_PASSWORD=§P"},
	{"docker run", "postgres", "docker run --name db.internal -e POSTGRES_PASSWORD=§P -p 5432:5432 postgres:17"},
	{"kubectl, a secret", "postgres", "apiVersion: v1\ndata:\n  password: §B\n  host: db.internal\nkind: Secret"},
	{"kubectl, a container", "postgres", "    env:\n    - name: PGPASSWORD\n      value: §P\n    - name: PGHOST\n      value: db.internal"},
	{"kubectl create", "postgres", "kubectl create secret generic db --from-literal=password=§P --from-literal=host=db.internal"},
	{"ADO.NET", "mssql", "Server=db.internal,1433;Database=shop;User Id=marmot;Password=§P;Encrypt=True;"},
	{"ADO.NET, Pwd", "mssql", "Server=db.internal;Database=shop;Uid=marmot;Pwd=§P;"},
	{"ADO.NET in quotes", "mssql", "Server=db.internal;Uid=marmot;Password=\"§P\";"},
	{"JDBC of SQL Server", "mssql", "jdbc:sqlserver://db.internal:1433;databaseName=shop;user=marmot;password=§P"},
	{"ODBC in braces", "mssql", "Driver={ODBC Driver 18 for SQL Server};Server=db.internal;Uid=marmot;Pwd={§P};"},
	{"JDBC of Oracle", "oracle", "jdbc:oracle:thin:marmot/§P@//db.internal:1521/ORCL"},
	{"sqlplus", "oracle", "sqlplus marmot/§P@db.internal:1521/ORCL"},
	{"libpq", "postgres", "host=db.internal port=5433 user=marmot password=§P dbname=shop"},
	{"libpq in quotes", "postgres", "psql \"host=db.internal user=marmot password='§P' dbname=shop\""},
	{"pgpass", "postgres", "db.internal:5433:shop:marmot:§P"},
	{"psql", "postgres", "PGPASSWORD=§P psql -h db.internal -U marmot shop"},
	{"psql in quotes", "postgres", "PGPASSWORD='§P' psql -h db.internal -U marmot shop"},
	{"mysql", "mysql", "mysql -h db.internal -u marmot -p§P shop"},
	{"mysql in quotes", "mysql", "mysql -h db.internal -u marmot -p'§P' shop"},
	{"mysql, long", "mysql", "mysql --host=db.internal --user=marmot --password=§P shop"},
	{"mysqldump over two lines", "mysql", "mysqldump -h db.internal \\\n  -u marmot -p§P shop"},
	{"my.cnf", "mysql", "[client]\nhost=db.internal\nuser=marmot\npassword=§P"},
	{"redis-cli", "redis", "redis-cli -h db.internal -a §P"},
	{"redis-cli, long", "redis", "redis-cli -h db.internal --pass §P"},
	{"mongosh", "mongodb", "mongosh db.internal -u marmot -p §P"},
	{"mongosh, long", "mongodb", "mongosh --host db.internal --username marmot --password §P"},
	{"clickhouse-client", "clickhouse", "clickhouse-client --host db.internal --user marmot --password §P"},
	{"sqlcmd", "mssql", "sqlcmd -S db.internal -U marmot -P §P"},
	{"curl", "elasticsearch", "curl -u elastic:§P https://db.internal:9200/_cat/indices"},
	{"curl in quotes", "elasticsearch", "curl -u 'elastic:§P' https://db.internal:9200/_cat/indices"},
	{"curl, long", "elasticsearch", "curl --user elastic:§P https://db.internal:9200"},
	{"curl, options before it", "elasticsearch", "curl -sku elastic:§P https://db.internal:9200"},
	{"curl over two lines", "elasticsearch", "curl https://db.internal:9200 \\\n  -u elastic:§P"},
	{"curl, a header", "elasticsearch", "curl -H 'Authorization: Bearer §P' https://db.internal:9200"},
	{"curl, a key", "elasticsearch", "curl -H 'Authorization: ApiKey §P' https://db.internal:9200"},
	{"curl, basic", "elasticsearch", "curl -H 'Authorization: Basic §B' https://db.internal:9200"},
	{"curl, a header of its own", "qdrant", "curl -H 'api-key: §P' http://db.internal:6333"},
	{"httpie", "elasticsearch", "http -a elastic:§P https://db.internal:9200"},
	{"wget", "elasticsearch", "wget --http-user=elastic --http-password=§P https://db.internal:9200"},
	{"properties", "kafka", "bootstrap.servers=db.internal:9092\nsasl.jaas.config=org.apache.kafka.common.security.plain.PlainLoginModule required username=\"marmot\" password=\"§P\";"},
	{"INI", "postgres", "[db]\nhost = db.internal\npass = §P"},
	{"TOML", "postgres", "[db]\nhost = \"db.internal\"\npassword = \"§P\""},
	{"Python", "postgres", "psycopg2.connect(host='db.internal', user='marmot', password='§P', dbname='shop')"},
	{"Terraform", "postgres", "resource \"x\" \"y\" {\n  host     = \"db.internal\"\n  password = \"§P\"\n}"},
	{"XML", "mssql", "<add name=\"x\" host=\"db.internal\" password=\"§P\" />"},
	{"XML, an element", "mssql", "<host>db.internal</host><password>§P</password>"},
	{"words", "postgres", "postgres on db.internal, user marmot, password §P"},
	{"words with is", "postgres", "postgres on db.internal, user marmot, the password is §P"},
	{"words with a colon", "postgres", "postgres on db.internal\nuser: marmot\npassword: §P"},
	{"words, user and password", "postgres", "postgres on db.internal, login marmot / §P"},
	{"words, a bracket", "postgres", "postgres on db.internal, marmot (pw: §P)"},
	{"words, with", "postgres", "postgres on db.internal, log in as marmot with §P"},
	{"a table", "postgres", "| host | user | password |\n|---|---|---|\n| db.internal | marmot | §P |"},
	{"German", "postgres", "postgres auf db.internal, Benutzer marmot, Passwort: §P"},
	{"French", "postgres", "postgres sur db.internal, mot de passe : §P"},
}

const pwLetters, pwSigns = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789", "@:/?#%&=+$!*()[]{}<>|^~,.;-_"

// somePasswords are random, half of letters and digits and half with signs among them. Blanks and quotes are left out, as they end a value for people too.
func somePasswords(n int) []string {
	r := rand.New(rand.NewPCG(24, 12)) //nolint:gosec // the same ones each time
	var out []string
	for i := range n {
		b := make([]byte, 8+r.IntN(14))
		for j := range b {
			b[j] = pwLetters[r.IntN(len(pwLetters))]
			if i%2 == 1 && r.IntN(5) == 0 {
				b[j] = pwSigns[r.IntN(len(pwSigns))]
			}
		}
		out = append(out, string(b))
	}
	return out
}

var nameParts = regexp.MustCompile(`[\w.-]{4,}`)

// A model that takes any part of a password for a name, a host or an account gets it onto no page. This is a model at its worst; a password a person types reaches it anyway, and what counts is that Marmot does not write it down once more, in an address and on a button.
func TestReview2AnyPartOfAPasswordTakenForSomethingElse(t *testing.T) {
	svc, tr := quiet(t, coreSources(t), `{}`, `{}`)
	calls, slowest := 0, time.Duration(0)
	passwords := somePasswords(60)
	for _, shape := range pastedShapes {
		leaks, tries, example := 0, 0, ""
		for _, pw := range passwords {
			enc, b64 := url.QueryEscape(pw), base64.StdEncoding.EncodeToString([]byte(pw))
			words := strings.NewReplacer("§P", pw, "§E", enc, "§B", b64).Replace(shape.text)
			written := pw
			if strings.Contains(shape.text, "§E") {
				written = enc
			} else if strings.Contains(shape.text, "§B") {
				written = b64
			}
			tries++
			leaked := ""
			for _, part := range append(nameParts.FindAllString(written, -1), written) {
				part = strings.Trim(part, "-.")
				if len(part) < 4 || strings.Contains(strings.Replace(words, written, "", 1), part) {
					continue
				}
				for _, in := range []prepareInput{
					{Source: shape.source, Host: "db.internal", User: part, Database: part, Name: part, Like: part},
					{Source: shape.source, Host: part}, {Source: shape.source, Account: part}, {Source: shape.source, Host: part + ":5432"},
					{Source: shape.source, Host: part + "/shop"}, {Source: shape.source, Host: "https://" + part}, {Source: "metabase", Host: "https://db.internal/" + part}, {Source: part, Host: "db.internal"},
				} {
					calls++
					start := time.Now()
					pages, fixed := svc.prepare(t.Context(), tr, in, words)
					say := string(fixed)
					slowest = max(slowest, time.Since(start))
					out := say
					for _, p := range pages {
						q, _ := url.QueryUnescape(p.path)
						out += "\n" + p.label + "\n" + q
					}
					if strings.Contains(strings.ToLower(out), strings.ToLower(part)) && leaked == "" {
						leaked = fmt.Sprintf("%q, a model that gave %+v: %q", words, in, strings.TrimSpace(out))
					}
				}
			}
			if leaked != "" {
				leaks++
				if example == "" {
					example = leaked
				}
			}
		}
		if leaks > 0 {
			t.Errorf("%s: %d of %d passwords, such as %.600s", shape.name, leaks, tries, example)
		}
	}
	t.Logf("%d shapes, %d passwords, %d calls, the slowest %s", len(pastedShapes), len(passwords), calls, slowest)
}

// What a model does with a pasted address by plain rules, right or wrong: the part behind the first @, behind the last, up to the first slash.
func TestReview2AnAddressTakenApartInTheUsualWays(t *testing.T) {
	svc, tr := quiet(t, coreSources(t), `{}`, `{}`)
	leaks := map[string][]string{}
	for _, pw := range somePasswords(400) {
		address := "postgres://marmot:" + pw + "@db.internal/shop"
		_, rest, _ := strings.Cut(address, "://")
		_, first, _ := strings.Cut(rest, "@")
		first, _, _ = strings.Cut(first, "/")
		login, _, _ := strings.Cut(rest, "@")
		slash, _, _ := strings.Cut(rest, "/")
		for how, host := range map[string]string{"behind the first @": first, "before the first @": login, "before the first slash": slash, "all of it": address, "without a scheme": rest} {
			pages, fixed := svc.prepare(t.Context(), tr, prepareInput{Source: "postgres", Host: host}, "connect "+address)
			say := string(fixed)
			out := say
			for _, p := range pages {
				q, _ := url.QueryUnescape(p.path)
				out += "\n" + p.label + "\n" + q
			}
			for _, part := range nameParts.FindAllString(pw, -1) {
				if part = strings.Trim(part, "-."); len(part) >= 4 && strings.Contains(out, part) && !slices.Contains(leaks[how], address) {
					leaks[how] = append(leaks[how], address+" -> "+strings.TrimSpace(out))
				}
			}
		}
	}
	for how, all := range leaks {
		t.Errorf("%s: %d of 400, such as %.400s", how, len(all), all[0])
	}
}
