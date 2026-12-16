package asyncapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaWithField is a JSON Schema object whose only property is field, so a test can tell whether a referenced document's content reached an asset.
func schemaWithField(field string) string {
	return fmt.Sprintf(`{"type":"object","properties":{%q:{"type":"string"}}}`, field)
}

// TestDiscoverResolvesOnlyRefsWithinTheSpec checks that a $ref to a URL or to a file is left unresolved, so discovery makes no request and copies no file into the catalog, while refs within the spec still resolve and every channel is still catalogued.
func TestDiscoverResolvesOnlyRefsWithinTheSpec(t *testing.T) {
	const (
		remoteField   = "remote_field_from_url"
		absoluteField = "absolute_field_from_file"
		relativeField = "relative_field_from_file"
		siblingField  = "sibling_field_from_file"
		localField    = "local_field_from_components"
	)

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"payload":%s}`, schemaWithField(remoteField))
	}))
	defer server.Close()

	outsideDir := t.TempDir()
	absoluteFile := filepath.Join(outsideDir, "absolute.json")
	require.NoError(t, os.WriteFile(absoluteFile, []byte(schemaWithField(absoluteField)), 0o600))
	relativeTarget := filepath.Join(outsideDir, "relative.json")
	require.NoError(t, os.WriteFile(relativeTarget, []byte(schemaWithField(relativeField)), 0o600))

	specDir := t.TempDir()
	relativeRef, err := filepath.Rel(specDir, relativeTarget)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(specDir, "sibling.json"), []byte(schemaWithField(siblingField)), 0o600))

	spec := fmt.Sprintf(`asyncapi: 3.0.0
info:
  title: Refs
  version: 1.0.0
channels:
  remote:
    address: refs.remote
    messages:
      Remote:
        $ref: '%s/message.json'
  absolute:
    address: refs.absolute
    messages:
      Absolute:
        payload:
          $ref: '%s'
  relative:
    address: refs.relative
    messages:
      Relative:
        payload:
          $ref: '%s'
  sibling:
    address: refs.sibling
    messages:
      Sibling:
        payload:
          $ref: './sibling.json'
  local:
    address: refs.local
    messages:
      Local:
        $ref: '#/components/messages/Local'
components:
  messages:
    Local:
      payload:
        type: object
        properties:
          %s:
            type: string
operations:
  sendRemote:
    action: send
    channel:
      $ref: '#/channels/remote'
  sendLocal:
    action: send
    channel:
      $ref: '#/channels/local'
`, server.URL, absoluteFile, relativeRef, localField)
	require.NoError(t, os.WriteFile(filepath.Join(specDir, "refs.yaml"), []byte(spec), 0o600))

	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"spec_path": specDir})
	require.NoError(t, err)

	assert.Zero(t, requests.Load(), "discovery should not fetch a $ref URL")

	out, err := json.Marshal(result)
	require.NoError(t, err)
	for _, field := range []string{remoteField, absoluteField, relativeField, siblingField} {
		assert.NotContains(t, string(out), field, "content behind a $ref outside the spec should not reach the catalog")
	}

	byName := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		if a.Name != nil {
			byName[*a.Name] = a
		}
	}
	for _, name := range []string{"Refs", "refs.remote", "refs.absolute", "refs.relative", "refs.sibling", "refs.local"} {
		assert.Contains(t, byName, name, "an unresolved $ref should not stop the spec being catalogued")
	}
	assert.Contains(t, byName["refs.local"].Schema["Local_payload"], localField, "a $ref within the spec should still resolve")
	assert.NotEmpty(t, result.Lineage, "operations should still produce lineage")
}
