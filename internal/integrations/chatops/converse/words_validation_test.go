package converse

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/assistant"
)

func TestARefusalSaysWhatToDoNext(t *testing.T) {
	for err, next := range map[error]string{
		assistant.ErrInvalid:   "shorter",
		assistant.ErrBusy:      "again",
		assistant.ErrNoModel:   "administrator",
		assistant.ErrNoDefault: "administrator",
	} {
		if text := refusal(err); !strings.Contains(text, next) {
			t.Errorf("%q does not say what to do: it lacks %q", text, next)
		}
	}
}
