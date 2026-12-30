package assistant

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

type heldByRule struct {
	Models
	fixed bool
}

func (h heldByRule) WithheldFrom(context.Context, sensitivity.Held) (modelconn.Withheld, error) {
	return modelconn.Withheld{Fixed: h.fixed}, nil
}

// Chat apps have no Allow button, so the sentence there says what whoever asked can do, and nothing they cannot.
func TestWhatIsSaidWhereAToolsResultWasHeldBack(t *testing.T) {
	for name, tc := range map[string]struct {
		location modelconn.Location
		fixed    bool
		want     string
	}{
		"outside":               {modelconn.LocationExternal, false, "Claude runs outside your network, so Marmot won't give it live data. An administrator can allow this."},
		"at a provider":         {modelconn.LocationPrivate, false, "Claude runs at a provider, so Marmot won't give it live data. An administrator can allow this."},
		"nobody said where":     {"", false, "Claude may run outside your network, so Marmot won't give it live data. An administrator can allow this."},
		"fixed by the settings": {modelconn.LocationExternal, true, "Claude runs outside your network, so Marmot won't give it live data. Marmot's configuration sets this."},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Service{models: heldByRule{fixed: tc.fixed}}
			refusal := &modelconn.RefusedError{Reason: modelconn.ReasonUntraced, Connection: modelconn.Connection{Name: "Claude", Location: tc.location}}
			assert.Equal(t, tc.want, s.toolHeldWords(t.Context(), refusal, Caller{}))
		})
	}
}
