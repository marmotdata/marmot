package mlflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSourcesAreSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, map[string]any{"mlflow.source.git.repoURL": "https://h.example.com:8443/x"}, keyValueMap([]keyValue{{Key: "mlflow.source.git.repoURL", Value: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}}))
	assert.Equal(t, map[string]any{"uri": "https://h.example.com:8443/x", "n": []any{"https://h.example.com:8443/x"}}, jsonOrString(`{"uri":"https://u:p4ss@h.example.com:8443/x?t=p4ss","n":["https://u:p4ss@h.example.com:8443/x?t=p4ss"]}`))
	assert.Equal(t, "https://h.example.com:8443/x", datasetURI("https://u:p4ss@h.example.com:8443/x?t=p4ss"))
}
