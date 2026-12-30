package dataquery

import (
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const refusedByPostgres = "connecting to PostgreSQL: failed to connect to `user=reader database=shop`: 127.0.0.1:5432 (127.0.0.1): failed SASL auth: FATAL: password authentication failed for user \"reader\" (SQLSTATE 28P01)"

func TestSignInRefusedGoesByTheKindOfErrorAndNotByItsWords(t *testing.T) {
	for said, want := range map[string]bool{
		refusedByPostgres: true,
		"starting read-only transaction: failed to connect to `user=reader database=shop`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: password authentication failed for user \"reader\" (SQLSTATE 28P01)": true,
		"planning statement: FATAL: role \"reader\" is not permitted to log in (SQLSTATE 28000)":                                                                                                                 true,
		"starting read-only transaction: Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1' (using password: YES)":                                                                                   true,
		"connecting to MySQL: pinging database: Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1' (using password: YES)":                                                                            true,
		"opening a session: mssql: login error: Login failed for user 'reader'.":                                                                                                                                 true,
		"connecting to ClickHouse: pinging ClickHouse: code: 516, message: reader: Authentication failed: password is incorrect":                                                                                 true,
		"planning statement: code: 516, message: reader: Authentication failed: password is incorrect":                                                                                                           true,
		"loading catalog connectors: trino: query failed (401 Unauthorized): \"Access Denied: Invalid credentials\"":                                                                                             true,
		"submitting statement: API error (status 401): Credential was not sent or was of an unsupported type":                                                                                                    true,
		"planning statement: Snowflake answered 401: JWT token is invalid (code 390144)":                                                                                                                         true,
		"planning statement: googleapi: Error 401: Request had invalid authentication credentials., authError":                                                                                                   true,
		"/api/datasources: Unauthorized: Invalid API key":                                                                                                                                                        true,
		"Marquez: 401 no such key":                                                 true,
		"/api/v4/tickets: HTTP 401 Unauthorized":                                   true,
		"GET /posts.json: Discourse answered 401":                                  true,
		"the server has asked for the client to provide credentials: Unauthorized": true,
		"Unauthorized": true,
		`listing data sources to find "prom" (the token needs to list them): /api/datasources: Unauthorized: Failed to verify JWT`: true,

		"iterating rows: ERROR: invalid input syntax for type integer: \"401 Main Street\" (SQLSTATE 22P02)":                                 false,
		"iterating rows: ERROR: invalid input syntax for type integer: \"login failed\" (SQLSTATE 22P02)":                                    false,
		"iterating rows: ERROR: invalid input syntax for type integer: \"password authentication failed (SQLSTATE 28P01)\" (SQLSTATE 22P02)": false,
		"executing statement: ERROR: HTTP 401: Unauthorized: login failed (SQLSTATE P0001)":                                                  false,
		"executing statement: Error 1644 (45000): Snowflake answered 401: Unauthorized":                                                      false,
		"executing statement: Error 1292 (22007): Truncated incorrect INTEGER value: 'Error 1045 (28000): Access denied for user'":           false,
		"iterating rows: mssql: Conversion failed when converting the varchar value '401 Unauthorized' to data type int.":                    false,
		"iterating rows: mssql: HTTP 401: Unauthorized":                                                                                      false,
		"iterating rows: code: 72, message: Cannot parse string 'HTTP 401: authentication failed' as Int64":                                  false,
		"iterating rows: trino: query failed (200 OK): \"USER_ERROR: Cannot cast 'status 401' to INT\"":                                      false,
		"iterating rows: googleapi: Error 400: Bad int64 value: 401 Unauthorized, invalidQuery":                                              false,
		"iterating rows: could not read 401 Main Street":                                                                                     false,
		`iterating rows: trino: query failed (200 OK): "USER_ERROR: can't cast \"HTTP 401\" to INT"`:                                         false,
		`could not read "a" and "HTTP 401: x`:                                                                                                false,
		"iterating rows: can't cast 'HTTP 401' to a number":                                                                                  false,
		"iterating rows: login failed": false,
		"planning statement: ERROR: column \"unauthorized\" does not exist (SQLSTATE 42703)": false,
		"permission denied for table orders":                                                 false,
		"connecting to PostgreSQL: failed to connect to `user=reader database=shop`: 10.0.0.1:401 (10.0.0.1): dial error: dial tcp 10.0.0.1:401: connection refused": false,
		"connecting to PostgreSQL: failed to connect to `user=reader database=shop`: FATAL: database \"shop\" does not exist (SQLSTATE 3D000)":                       false,
		"/api/datasources: Forbidden: login failed":   false,
		"api_key, token_file or audience is required": false,
		"14012 rows": false,
	} {
		assert.Equal(t, want, SignInRefused(errors.New(said)), said)
		assert.Equal(t, want, SignInRefused(status.Error(codes.Unknown, said)), "from a plugin: %s", said)
	}
	assert.True(t, SignInRefused(status.Error(codes.Unauthenticated, "who are you")), "the code says it")
	assert.False(t, SignInRefused(&pluginsdk.CertificateError{Fingerprint: "ab"}), "a certificate Marmot does not trust is not a sign-in the system refused")
	assert.False(t, SignInRefused(nil))
}

func TestForAReaderNamesNoAccountAndNoAddress(t *testing.T) {
	for said, want := range map[string]string{
		refusedByPostgres: "the source did not accept the pipeline's sign-in",
		"connecting to PostgreSQL: failed to connect to `user=reader database=shop`: 10.0.0.1:5432 (db.internal): dial error: connection refused": "Marmot could not connect to the source",
		"starting transaction: dial tcp: lookup db.internal: no such host":                                                                        "Marmot could not connect to the source",
		"iterating rows: ERROR: invalid input syntax for type integer: \"401 Main Street\" (SQLSTATE 22P02)":                                      "iterating rows: ERROR: invalid input syntax for type integer: \"401 Main Street\" (SQLSTATE 22P02)",
		"planning statement: ERROR: relation \"nosuch\" does not exist (SQLSTATE 42P01)":                                                          "planning statement: ERROR: relation \"nosuch\" does not exist (SQLSTATE 42P01)",
		"ERROR: permission denied to set role \"reader\" (SQLSTATE 42501)":                                                                        "ERROR: permission denied to set role … (SQLSTATE 42501)",
		"Error 1142 (42000): SELECT command denied to user 'reader'@'10.0.0.1' for table 'pay'":                                                   "Error 1142 (42000): SELECT command denied to user … for table 'pay'",
		"something odd: Login failed for user 'reader'.":                                                                                          "something odd: Login failed for user ….",
		"password authentication failed for user reader at 10.0.0.1":                                                                              "password authentication failed for user … at …",
		"The server principal \"reader\" is not able to access the database \"pay\"":                                                              "The server principal … is not able to access the database \"pay\"",
		"code: 497, message: reader: Not enough privileges. To execute this query":                                                                "code: 497, message: …: Not enough privileges. To execute this query",
		"User: arn:aws:iam::1:user/reader is not authorized to perform: athena:Get":                                                               "User: … is not authorized to perform: athena:Get",
		"account reader@corp.example is locked":                                                                                                   "account … is locked",
		"marmot@shop.iam.gserviceaccount.com lacks bigquery.jobs.create":                                                                          "… lacks bigquery.jobs.create",
		"could not read jane@example.com as a number":                                                                                             "could not read jane@example.com as a number",
		"User reader@corp.example does not have access":                                                                                           "User … does not have access",
		"Get \"https://db.internal:8443/v1/statement\": EOF":                                                                                      "Get \"https://…/v1/statement\": EOF",
		"read tcp 10.0.0.2:41000->10.0.0.1:5432: connection reset by peer":                                                                        "read tcp …->…: connection reset by peer",
		"query failed on db-1.internal:5432":                                                                                                      "query failed on …",
	} {
		assert.Equal(t, want, ForAReader(errors.New(said)), said)
	}
}

func TestHideSignInLeavesEveryOtherFailure(t *testing.T) {
	const other, instead = "relation \"shop\" does not exist", "The source did not accept the pipeline's sign-in."
	const quoted = "iterating rows: ERROR: invalid input syntax for type integer: \"login failed\" (SQLSTATE 22P02)"
	for _, c := range []struct{ said, reason, want string }{
		{refusedByPostgres, ReasonSourceError, instead},
		{other, ReasonSourceError, other},
		{quoted, ReasonSourceError, quoted},
		{"password authentication failed for user reader at 10.0.0.1", ReasonSourceError, "password authentication failed for user … at …"},
	} {
		said, detail := c.said, map[string]any{"reason": c.said, "rule": "x"}
		q := &Query{Statement: "SELECT 1", Error: &said, DecisionDetail: detail, OutcomeReason: c.reason}
		q.HideSignIn()
		assert.Equal(t, c.want, *q.Error)
		assert.Equal(t, map[string]any{"reason": c.want, "rule": "x"}, q.DecisionDetail)
		assert.Equal(t, c.said, detail["reason"], "what was logged stays")
		assert.Equal(t, c.said, said)
	}
	const own = "no role for user reader"
	q := &Query{DecisionDetail: map[string]any{"reason": own}, OutcomeReason: ReasonPolicy}
	q.HideSignIn()
	assert.Equal(t, own, q.DecisionDetail["reason"], "Marmot's own words are not a source's")
	(&Query{}).HideSignIn()
}
