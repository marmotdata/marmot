package databricks

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// This file is the same in every plugin that sends the words of a failed run's error.

func TestRunErrorKeepsTheWords(t *testing.T) {
	for in, want := range map[string]string{
		`ValueError: no rate for EUR`:                                        `ValueError: no rate for EUR`,
		"  \n\nValueError: first\nsecond line\nthird":                        `ValueError: first`,
		"Error occurred while executing op \"load\":\n\nKeyError: 'region'":  `Error occurred while executing op "load": KeyError: 'region'`,
		"\x1b[31mAnalysisException\x1b[0m:\ttable\u200b not found\r\nmore":   `AnalysisException: table not found`,
		`Incorrect username or password was specified.`:                      `Incorrect username or password was specified.`,
		`JSONDecodeError: Invalid token: unexpected end of input`:            `JSONDecodeError: Invalid token: unexpected end of input`,
		`KeyError: 'password'`:                                               `KeyError: 'password'`,
		`FileNotFoundError: s3://lake/orders/2026-12-30 (contact a@b.com)`:   `FileNotFoundError: s3://lake/orders/2026-12-30 (contact a@b.com)`,
		`relation "public.orders" does not exist at line 3: SELECT * FROM x`: `relation "public.orders" does not exist at line 3: SELECT * FROM x`,
		``:      ``,
		" \n\t": ``,
	} {
		assert.Equal(t, want, runError(in), in)
	}
}

func TestRunErrorTakesOutSecrets(t *testing.T) {
	const secret = "hunt3rTwo"
	for _, in := range []string{
		`could not connect to postgres://app:hunt3rTwo@db.example.com:5432/shop?sslmode=on`,
		`could not connect to app:hunt3rTwo@db.example.com:5432`,
		`connection failed: host=db user=app password=hunt3rTwo port=5432`,
		`connection failed: host=db user=app password='hunt3rTwo' port=5432`,
		`bad settings {"user": "app", "password": "hunt3rTwo"}`,
		`bad settings {'client_secret': 'hunt3rTwo', 'region': 'eu'}`,
		`PGPASSWORD=hunt3rTwo psql -h db: exit status 1`,
		`Command '['dbt', 'run', '--password', 'hunt3rTwo']' returned non-zero exit status 1.`,
		`Command dbt run --password hunt3rTwo returned non-zero exit status 1.`,
		`401 for request with Authorization: Bearer hunt3rTwo.abcdef`,
		`api_key=hunt3rTwo is not valid`,
		`Invalid access token: hunt3rTwo`,
		`x-api-key: hunt3rTwo was refused`,
		`AccountKey=hunt3rTwo;EndpointSuffix=core.windows.net`,
		`403 for https://lake.example.com/orders?X-Amz-Signature=hunt3rTwo&X-Amz-Date=1`,
		`token ghp_hunt3rTwohunt3rTwohunt3rTwo was revoked`,
		"password=\nhunt3rTwo:\nhunt3rTwo",
		`password=` + strings.Repeat("x", maxRunError-15) + secret,
	} {
		assert.NotContains(t, runError(in), secret, in)
	}
	assert.Equal(t, `connection failed: host=db user=app password=*** port=5432`, runError(`connection failed: host=db user=app password=hunt3rTwo port=5432`))
}

func TestRunErrorIsCut(t *testing.T) {
	got := runError(strings.Repeat("é", 100_000))
	assert.Equal(t, maxRunError+1, utf8.RuneCountInString(got))
	assert.True(t, strings.HasSuffix(got, "…"))
	// A secret that the cut would split is taken out before it.
	got = runError(strings.Repeat("a ", maxRunError/2-10) + "postgres://app:hunt3rTwo@db.example.com/shop")
	assert.NotContains(t, got, "hunt")
}

func TestWithRunErrorAddsNothingForAnEmptyError(t *testing.T) {
	facets := map[string]any{}
	withRunError(facets, " \n")
	assert.Empty(t, facets)
	withRunError(facets, "ValueError: no")
	assert.Equal(t, map[string]any{"errorMessage": map[string]any{"message": "ValueError: no"}}, facets)
}
