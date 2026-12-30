package hive

import (
	"context"
	"errors"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A table that SHOW TABLES lists and DESCRIBE refuses is there, so it must not read as dropped.
func TestATableThatCannotBeDescribedIsNamed(t *testing.T) {
	for name, tc := range map[string]struct {
		refused string
		sent    []string
		notRead []string
	}{
		"one table refused": {"`salaries`", []string{"shop", "orders"}, []string{"Table", "View"}},
		"nothing refused":   {"nothing", []string{"shop", "orders", "salaries"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Source{}
			_, err := s.Validate(pluginsdk.RawConfig{"host": "hive"})
			require.NoError(t, err)
			d := &discovery{source: s, known: map[string]string{}, client: &client{query: func(_ context.Context, statement string) ([]string, [][]any, error) {
				switch {
				case strings.HasPrefix(statement, "SHOW TABLES"):
					return []string{"tab_name"}, [][]any{{"orders"}, {"salaries"}}, nil
				case strings.HasPrefix(statement, "DESCRIBE FORMATTED") && strings.Contains(statement, tc.refused):
					return nil, nil, errors.New("Permission denied: Principal [name=marmot, type=USER] does not have following privileges for operation DESCTABLE [[SELECT] on Object]")
				}
				return nil, nil, nil
			}}}
			d.discoverDatabase(t.Context(), "shop")

			var sent, types []string
			for _, a := range d.assets {
				sent = append(sent, *a.Name)
			}
			for _, part := range d.notRead {
				assert.Equal(t, *d.assets[0].MRN, part.Under)
				assert.NotEmpty(t, part.Reason)
				types = append(types, part.Type)
			}
			assert.Equal(t, tc.sent, sent)
			assert.Equal(t, tc.notRead, types)
		})
	}
}
