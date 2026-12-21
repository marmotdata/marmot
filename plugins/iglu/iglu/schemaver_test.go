package iglu

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSchemaKey(t *testing.T) {
	k, err := parseSchemaKey("iglu:com.acme/checkout/jsonschema/1-0-2")
	require.NoError(t, err)
	assert.Equal(t, schemaKey{Vendor: "com.acme", Name: "checkout", Format: "jsonschema", Version: schemaVer{1, 0, 2}}, k)
	assert.Equal(t, "iglu:com.acme/checkout/jsonschema/1-0-2", k.String())

	k, err = parseSchemaKey(" com.acme-corp/add_to-cart/jsonschema/10-11-0 ")
	require.NoError(t, err)
	assert.Equal(t, "com.acme-corp/add_to-cart/jsonschema/10-11-0", k.path())

	for _, bad := range []string{"", "iglu:com.acme/checkout/jsonschema", "com.acme/checkout/jsonschema/0-0-1", "com.acme/checkout/jsonschema/1-01-0", "com.acme/check.out/jsonschema/1-0-0", "../x/jsonschema/1-0-0", "com.acme/checkout/json schema/1-0-0"} {
		_, err := parseSchemaKey(bad)
		assert.Error(t, err, bad)
	}
}

func TestSchemaVerOrder(t *testing.T) {
	var vs []schemaVer
	for _, s := range []string{"2-0-0", "1-10-0", "1-2-0", "1-0-10", "1-0-2"} {
		v, err := parseSchemaVer(s)
		require.NoError(t, err)
		vs = append(vs, v)
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].less(vs[j]) })
	var got []string
	for _, v := range vs {
		got = append(got, v.String())
	}
	assert.Equal(t, []string{"1-0-2", "1-0-10", "1-2-0", "1-10-0", "2-0-0"}, got)
}
