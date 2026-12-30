package mongodb

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/mongo"
)

func TestListingError_SaysWhenALoginIsProbablyMissing(t *testing.T) {
	refused := mongo.CommandError{Code: notAuthorized, Name: "Unauthorized", Message: "Command listDatabases requires authentication"}
	other := errors.New("no reachable servers")
	for name, tc := range map[string]struct {
		config Config
		err    error
		says   string
	}{
		"no login":                  {Config{Host: "db.internal"}, refused, "a login is probably missing"},
		"an address without one":    {Config{ConnectionURI: "mongodb://db.internal"}, refused, "a login is probably missing"},
		"a user who may not":        {Config{Host: "db.internal", User: "marmot"}, refused, "readAnyDatabase"},
		"a login in the address":    {Config{ConnectionURI: "mongodb://marmot:Kestrel77@db.internal"}, refused, "readAnyDatabase"},
		"anything else that failed": {Config{Host: "db.internal"}, other, "listing the databases"},
	} {
		got := tc.config.listingError(tc.err)
		assert.ErrorContains(t, got, tc.says, name)
		assert.ErrorContains(t, got, tc.err.Error(), name)
		assert.NotContains(t, got.Error(), "Kestrel77", name)
	}
}
