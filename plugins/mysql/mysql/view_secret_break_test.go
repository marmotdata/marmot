package mysql

import (
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// asServerWrites gives a text the way this server writes it in a view's SQL.
func asServerWrites(text string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'", "\n", "\\n").Replace(text) + "'"
}

// TestShowsSecret_KnowsWhereAStringEnds builds SQL from strings, names, comments and code that are easy to take for one another, and knows of each whether a secret is in a string or a comment.
func TestShowsSecret_KnowsWhereAStringEnds(t *testing.T) {
	r := rand.New(rand.NewSource(1)) // #nosec G404 -- the same texts on each run
	pick := func(from []string) string { return from[r.Intn(len(from))] }
	tricky := []string{"", "'", "''", `\`, `\\`, `\'`, "\"", "`", "--", "/*", "*/", "it's", `C:\`, "a\nb", "é", "\xff", "%", "$$", "password", "=", ";"}
	secrets := []string{"password=HUNTER2", "postgres://u:HUNTER2@h/db", "Bearer HUNTER2", `{"password": "HUNTER2"}`}
	for n := 0; n < 200000; n++ {
		var sql strings.Builder
		sql.WriteString("SELECT ")
		want := false
		for i := r.Intn(8); i >= 0; i-- {
			switch r.Intn(5) {
			case 0:
				sql.WriteString(asServerWrites(pick(tricky) + pick(tricky)))
			case 1:
				name := pick(tricky) + pick(tricky)
				sql.WriteString("`" + strings.ReplaceAll(name, "`", "`"+"`") + "x" + "`")
			case 2:
				sql.WriteString("password = token")
			case 3:
				sql.WriteString("(a - b) / c * d")
			case 4:
				if r.Intn(4) == 0 {
					sql.WriteString(asServerWrites(pick(tricky) + " " + pick(secrets) + pick([]string{"", " ", " " + pick(tricky)})))
					want = true
				}
			}
			sql.WriteString(pick([]string{", ", " ", "\n   "}))
		}
		if got := showsSecret(sql.String()); got != want {
			t.Fatalf("got %v for %q", got, sql.String())
		}
	}
}

// Whatever the text, valid SQL or not, the rule comes to an end without a panic.
func TestShowsSecret_NeverPanics(t *testing.T) {
	r := rand.New(rand.NewSource(2)) // #nosec G404 -- the same texts on each run
	parts := []string{"'", "\"", "`", `\`, "-", "/", "*", "\n", "\x00", "\xff", "é", "a", "(", "=", "password", "decrypt"}
	for n := 0; n < 300000; n++ {
		var sql strings.Builder
		for i := r.Intn(12); i > 0; i-- {
			sql.WriteString(parts[r.Intn(len(parts))])
		}
		s := sql.String()
		assert.NotPanics(t, func() { showsSecret(s) }, "%q", s)
	}
}

func TestShowsSecret_LongTextTakesLongerInStepWithItsLength(t *testing.T) {
	const size = 256 << 10
	for _, part := range []string{
		"'/*', ", "'--', ", "/*'x' ", "/* */", "/*/ ", "--\n", "-- ", "- ", "''", "'x' ", "'", "\"/*\", ", "\"", "\"it's\", ", "`", `\`, `'\' `, `'\\', `, "decrypt ", "decrypt_", "encrypt", "hmac  ",
		"password ", "password= ", "password=\"", "secret", "secret_", "basic ", "basic aaaaaaa ", "://", "://a:", "bearer ", "-----BEGIN ", "é", "\x00", "('pass=' ", "'://a:b ",
	} {
		for name, sql := range map[string]string{"plain": strings.Repeat(part, size/len(part)), "in a string": "'" + strings.Repeat(strings.ReplaceAll(part, "'", "''"), size/len(part)) + "'", "in a comment": "/*" + strings.Repeat(part, size/len(part))} {
			start := time.Now()
			showsSecret(sql)
			took := time.Since(start)
			if took > 5*time.Second {
				t.Errorf("%q %s: %v for %d bytes", part, name, took, len(sql))
			}
		}
	}
}

func TestShowsSecret_OrdinarySQLIsSent(t *testing.T) {
	for _, sql := range []string{
		"SELECT id FROM plans WHERE name = 'Basic monthly'", "SELECT CASE WHEN tier = 1 THEN 'Basic support' ELSE 'Premium support' END AS tier FROM plans",
		"SELECT sum(amount) FROM payroll WHERE kind = 'basic salary'", "SELECT id, encrypted, (price * qty) AS total FROM customers", "SELECT crypt(name, salt) FROM users",
		"SELECT id FROM events WHERE name IN ('password_reset', 'token_expired', 'secret_rotated')", "SELECT 'https://shop/reset?token=' || token FROM resets",
		"SELECT id FROM steps WHERE result = 'pass' AND kind = 'api_key'", "SELECT regexp_replace(note, '[^a-z]+', '') FROM notes", "SELECT id -- the basic plan\nFROM plans",
		"SELECT 'https://example.com:443/a@b' AS u", "SELECT concat(first, ' <', email, '>') FROM users", "SELECT a - -1 AS b, a / 2 * 3 AS c FROM t",
	} {
		assert.False(t, showsSecret(sql), sql)
	}
}
