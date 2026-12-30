package linear

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	f := newFake(t)
	whole := f.discover(t, map[string]any{"include_cycles": true})
	assert.Empty(t, whole.NotRead)

	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "issues(first") || strings.Contains(string(body), "cycles(first") {
			http.Error(w, `{"errors":[{"message":"Forbidden"}]}`, http.StatusForbidden)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
	result := f.discover(t, map[string]any{"include_cycles": true})
	team := ""
	for _, a := range whole.Assets {
		if a.Type == teamType && strings.HasSuffix(*a.MRN, "/eng") {
			team = *a.MRN
		}
	}
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: team, Type: issueType, Reason: "The issues of some teams could not be listed. The login may lack the right to list them."})
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: team, Type: cycleType, Reason: "The cycles of some teams could not be listed. The login may lack the right to list them."})
}
