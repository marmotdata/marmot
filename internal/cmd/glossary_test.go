package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGlossaryUpdateSendsOnlyTheFlagsGiven(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = nil
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"t1","name":"Refund"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	previous := viper.GetString("host")
	viper.Set("host", srv.URL)
	viper.Set("api_key", "test")
	t.Cleanup(func() {
		viper.Set("host", previous)
		viper.Set("api_key", "")
		resetFlags(glossaryCmd)
		rootCmd.SetArgs(nil)
	})

	for _, tc := range []struct {
		flags []string
		want  map[string]any
	}{
		{[]string{"--description", ""}, map[string]any{"description": ""}},
		{[]string{"--parent-id", ""}, map[string]any{"parent_term_id": ""}},
		{[]string{"--name", "Refund"}, map[string]any{"name": "Refund"}},
	} {
		resetFlags(glossaryCmd)
		rootCmd.SetArgs(append([]string{"glossary", "update", "t1"}, tc.flags...))
		require.NoError(t, rootCmd.Execute())
		for key, v := range sent {
			if v == nil {
				delete(sent, key)
			}
		}
		assert.Equal(t, tc.want, sent)
	}
}
