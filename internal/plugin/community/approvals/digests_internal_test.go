package approvals

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An approval that recorded no tools or triggers pins that: a binary that offers some later is refused, not learnt.
func TestAnEmptyApprovedDigestMeansNoneWereApproved(t *testing.T) {
	rec := Record{ID: "alice/warehouse", Version: "0.1.0"}
	require.NoError(t, heldToApproval(rec, Digests{}))
	assert.ErrorIs(t, heldToApproval(rec, Digests{Tools: "sha256:tools"}), ErrChanged)
	assert.ErrorIs(t, heldToApproval(rec, Digests{Triggers: "sha256:triggers"}), ErrChanged)

	rec.ToolsDigest = "sha256:tools"
	require.NoError(t, heldToApproval(rec, Digests{Tools: "sha256:tools"}))
	assert.ErrorIs(t, heldToApproval(rec, Digests{}), ErrChanged)
	assert.ErrorIs(t, heldToApproval(rec, Digests{Tools: "sha256:tools", Triggers: "sha256:triggers"}), ErrChanged)
}
