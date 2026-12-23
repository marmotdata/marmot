package modelconn

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/pkg/config"
)

// A configured model that does not say where it runs gets no sensitive data, which start-up says with the setting that is missing, while the rule goes by it.
func TestStartUpSaysWhatAMissingLocationStops(t *testing.T) {
	near := configured("Near")
	near.BaseURL, near.APIKey = "http://192.168.1.20:11434/v1", ""
	for name, tc := range map[string]struct {
		location string
		allowed  string
		told     bool
	}{
		"left out":                     {"", AllowedLocalPrivate, true},
		"left out, any model may have": {"", AllowedAny, false},
		"said":                         {"external", AllowedLocalPrivate, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := near
			m.Location = tc.location
			s := newService(t, false)
			out := logged(t)
			use(t, s, config.ModelsConfig{Connections: []config.ModelConfig{m}, SensitiveData: config.SensitiveDataConfig{Allowed: tc.allowed}})
			if !tc.told {
				assert.Empty(t, out.String())
				return
			}
			assert.Contains(t, out.String(), "models.connections[0].location")
			assert.Contains(t, out.String(), "answers and agents that need it stop")
			assert.Contains(t, out.String(), `"suggested":"local"`)
			list, err := s.List(t.Context())
			require.NoError(t, err)
			require.Empty(t, list[0].Location, "it is suggested and never assumed")
		})
	}
}
