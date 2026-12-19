//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnUpdateSignedByAnotherWorkflowIsRefused(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()
	rec := approve(t, m, img.ref)
	require.Equal(t, ".github/workflows/release.yml", rec.SignerWorkflow)

	s := goodSigner()
	s.Workflow = ".github/workflows/anything.yml"
	other := e.push("0.2.0", manifestYAML(t), s)
	_, err := m.ResolveUpdate(ctx, pluginID, other.ref)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "signature")

	same := e.push("0.3.0", manifestYAML(t), goodSigner())
	review, err := m.ResolveUpdate(ctx, pluginID, same.ref)
	require.NoError(t, err)
	assert.Equal(t, ".github/workflows/release.yml", review.Workflow)
}
