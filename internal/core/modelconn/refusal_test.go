package modelconn

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestARefusalIsToldWithoutTheData(t *testing.T) {
	for name, tc := range map[string]struct {
		rule  string
		holds sensitivity.Held
		send  sensitivity.Kind
		want  []Reason
	}{
		"rows":                     {"", sensitivity.Held{}, sensitivity.Rows, []Reason{ReasonSensitive}},
		"a tool's words":           {"", sensitivity.Held{}, sensitivity.Untraced, []Reason{ReasonUntraced}},
		"clean":                    {"", sensitivity.Held{}, sensitivity.Marmot, nil},
		"another model goes on":    {`{"allowed":"local_private","untraced":"sensitive","continue_on":"spare"}`, sensitivity.Held{}, sensitivity.Rows, nil},
		"an old history of no one": {"", sensitivity.Held{Class: sensitivity.Unknown, Why: "Stored before"}, sensitivity.Marmot, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, tc.rule, member("run", LocationExternal), member("spare", LocationLocal))
			var told []Reason
			f.svc.OnRefusal(func(ctx context.Context, r Refusal) {
				assert.Equal(t, "run", r.Connection.ID)
				require.NoError(t, ctx.Err())
				told = append(told, r.Reason)
			})
			// What the context already holds is refused as it is opened, the rest as it is sent
			s, err := f.svc.Open(t.Context(), Opening{Use: UseAgent, Run: "run", Holds: tc.holds})
			if err == nil {
				_, _ = s.Send(t.Context(), Turn{Text: []Piece{{Text: "canary", From: sensitivity.Origin{Kind: tc.send}}}}, nil)
			}
			assert.Equal(t, tc.want, told)
		})
	}
}
