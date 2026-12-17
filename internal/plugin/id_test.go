package plugin

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateIDAcceptsCoreAndCommunityIDs(t *testing.T) {
	for _, id := range []string{"postgresql", "s3", "google_drive", "kafka-connect", "alice/foo", "kelp-data/snowflake", "a/bc", "0x/9z"} {
		assert.NoError(t, ValidateID(id), id)
	}
}

func TestValidateIDRefusesWhatAPathOrAKeyCouldBeConfusedBy(t *testing.T) {
	for _, id := range []string{
		"", "/", "/foo", "foo/", "alice/foo/bar", "../x", "alice/..", "alice/.", "./foo", "a//b",
		"Alice/foo", "alice/Foo", "Postgres", "alice/foo bar", "alice/f", "-alice/foo", "alice-/foo", "alice/-foo",
		"alice:foo", "alice@foo", "alice/foo:bar", "a\\b", "alice/foo\x00", "post gres", "pg\n", "pg#1",
		strings.Repeat("a", 64), "alice/" + strings.Repeat("b", 40), strings.Repeat("a", 40) + "/foo",
	} {
		assert.Error(t, ValidateID(id), "%q", id)
	}
}

func TestCoreIDsNeverHoldASlash(t *testing.T) {
	assert.Error(t, ValidateCoreID("alice/foo"))
	assert.NoError(t, ValidateCoreID("postgresql"))
	assert.True(t, IsCommunityID("alice/foo"))
	assert.False(t, IsCommunityID("postgresql"))
}

func TestSplitCommunityID(t *testing.T) {
	owner, name, err := SplitCommunityID("kelp-data/snowflake")
	require.NoError(t, err)
	assert.Equal(t, "kelp-data", owner)
	assert.Equal(t, "snowflake", name)
	_, _, err = SplitCommunityID("snowflake")
	assert.Error(t, err)
}

func TestFileNameForIDIsOnePathElementAndNeverShared(t *testing.T) {
	assert.Equal(t, "postgresql", FileNameForID("postgresql"))
	assert.Equal(t, "alice@foo", FileNameForID("alice/foo"))
	// The two IDs the audit found colliding under a hyphen get different names.
	assert.NotEqual(t, FileNameForID("alice/foo-bar"), FileNameForID("alice-foo/bar"))
	assert.NotContains(t, FileNameForID("alice/foo"), "/")
}

// The longest community ID fits the 255 characters of the widened columns and the file name limit of every common filesystem with room to spare.
func TestLongestCommunityIDFitsItsColumnsAndFileNames(t *testing.T) {
	id := strings.Repeat("o", 39) + "/" + strings.Repeat("n", 39)
	require.NoError(t, ValidateID(id))
	assert.LessOrEqual(t, len(id), MaxIDLength)
	assert.Less(t, len("marmot-plugin-"+FileNameForID(id)), 255)
}

func TestRegisterValidatesTheIDAndItsKind(t *testing.T) {
	reg := newTestRegistry()
	assert.Error(t, reg.Register(pluginsdk.Meta{ID: "../escape"}, nil))
	assert.Error(t, reg.Register(pluginsdk.Meta{ID: "Upper"}, nil))
	assert.Error(t, reg.Register(pluginsdk.Meta{ID: "a/b/c"}, nil))
	// A namespaced ID is reserved for the confined community source, and a core ID may not be one.
	assert.ErrorContains(t, reg.Register(pluginsdk.Meta{ID: "alice/foo"}, nil), "sandboxed")
	assert.ErrorContains(t, reg.Register(pluginsdk.Meta{ID: "postgresql"}, NewCommunitySource(Binary{}, pluginsdk.Meta{ID: "postgresql"}, CommunityOptions{})), "community ID")
	require.NoError(t, reg.Register(pluginsdk.Meta{ID: "alice/foo"}, NewCommunitySource(Binary{}, pluginsdk.Meta{ID: "alice/foo"}, CommunityOptions{})))
	require.NoError(t, reg.Register(pluginsdk.Meta{ID: "postgresql"}, nil))
	entry, err := reg.Get("alice/foo")
	require.NoError(t, err)
	assert.Equal(t, "alice/foo", entry.Meta.ID)
}
