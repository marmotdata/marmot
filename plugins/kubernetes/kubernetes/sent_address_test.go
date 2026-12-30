package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFluxSourceIsSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"https://u:p4ss@github.com/me/app.git?t=p4ss": "https://github.com/me/app.git",
		"https://p4ss@github.com/me/app.git":          "https://github.com/me/app.git",
		"ssh://git@github.com/me/app.git":             "ssh://git@github.com/me/app.git",
		"https://u:p4 ss@github.com/me/app.git":       nil,
	} {
		metadata := map[string]any{}
		fluxProfile{}.enrich(&unstructured.Unstructured{Object: map[string]any{
			"kind": "GitRepository", "spec": map[string]any{"url": in, "endpoint": "u:p4ss@minio:9000"},
		}}, metadata)
		assert.Equal(t, want, metadata["url"], "%q", in)
		assert.Equal(t, "minio:9000", metadata["endpoint"])
	}
}
