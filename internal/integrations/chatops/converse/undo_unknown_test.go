package converse

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/assistant"
)

// A message whose change may have been undone does not say flatly that it is done.
func TestAChangeThatMayHaveBeenUndoneIsNotSaidToBeDone(t *testing.T) {
	assert.NotEqual(t, "Done.", stands(&assistant.Action{Status: assistant.ActionDone, UndoUnknown: true}))
}
