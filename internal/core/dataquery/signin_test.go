package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSignInRefused(t *testing.T) {
	for said, want := range map[string]bool{
		"failed SASL auth: FATAL: password authentication failed for user \"reader\" (SQLSTATE 28P01)": true,
		"Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1' (using password: YES)":         true,
		"mssql: login error: Login failed for user 'reader'.":                                          true,
		"/api/datasources: Unauthorized: Invalid API key":                                              true,
		"390100 (08004): Incorrect username or password was specified.":                                true,
		"permission denied for table orders":                                                           false,
		"relation \"shop\" does not exist":                                                             false,
		"dial tcp 10.0.0.1:5432: connect: connection refused":                                          false,
		"403 Forbidden": false,
		"api_key, token_file or audience is required": false,
	} {
		assert.Equal(t, want, SignInRefused(said, "SELECT 1"), said)
	}
	assert.False(t, SignInRefused(`column "unauthorized" does not exist`, `SELECT Unauthorized FROM orders`), "the system only quotes the question")
	assert.True(t, SignInRefused(`Unauthorized: invalid password`, `SELECT unauthorized FROM orders`))
}
