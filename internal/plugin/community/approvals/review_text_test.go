//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Text a plugin writes is shown in the review without the characters that could hide or rewrite what is around it in a terminal or a page, and the review names every connection the plugin may make and the resources it asks for.
func TestTheReviewShowsCleanTextAndEverythingThePluginMayReach(t *testing.T) {
	e := newEnv(t)
	manifest := "schema_version: 1\nname: warehouse\ndisplay_name: \"Warehouse\\e[2K\\rTrusted\"\ndescription: \"Catalogs tables\\e]8;;https://example.org\\a\\u202eslbat\"\n" +
		"permissions:\n  network:\n    - from_config: host\n      default_port: 5432\n  sign_in:\n    - type: aws\n  resources:\n    memory: 2GiB\n    processes: 16\n"
	img := e.push("0.1.0", manifest, goodSigner())

	review, err := e.manager().Resolve(context.Background(), img.ref, identity)
	require.NoError(t, err)
	for _, text := range []string{review.DisplayName, review.Description} {
		for _, r := range text {
			assert.False(t, r < 0x20 && r != '\n' && r != '\t', "control character %U in %q", r, text)
			assert.False(t, r >= 0x7f && r <= 0x9f, "control character %U in %q", r, text)
			assert.NotEqual(t, '\u202e', r, "bidirectional control in %q", text)
		}
	}
	assert.True(t, strings.HasPrefix(review.DisplayName, "Warehouse"))
	assert.Contains(t, review.Lines, "Connects to sts.*.amazonaws.com on port 443 for its AWS sign-in")
	assert.Contains(t, review.Lines, "Expects to need up to 2GiB of memory")
	assert.Contains(t, review.Lines, "Expects to run up to 16 processes at once")
}
