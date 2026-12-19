//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
)

func TestAnUpdateToAnOlderVersionIsRefusedUnlessAskedFor(t *testing.T) {
	e := newEnv(t)
	old := e.push("0.1.0", manifestYAML(t), goodSigner())
	current := e.push("0.2.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()
	approve(t, m, current.ref)

	for _, img := range []image{old, e.push("0.2.0", manifestYAML(t)+"\n# rebuilt\n", goodSigner())} {
		review, err := m.ResolveUpdate(ctx, pluginID, img.ref)
		require.NoError(t, err)
		assert.Contains(t, review.Notices, approvals.Notice{Kind: approvals.NoticeDowngrade, Value: "0.2.0"})

		_, err = m.ApproveUpdate(ctx, pluginID, approvals.UpdateRequest{Ref: img.ref, Digest: review.Digest, Permissions: review.Permissions}, "admin")
		require.ErrorIs(t, err, approvals.ErrInvalid)
		installed, err := m.Get(ctx, pluginID)
		require.NoError(t, err)
		assert.Equal(t, current.digest, installed.Digest, "nothing changed")
	}

	review, err := m.ResolveUpdate(ctx, pluginID, old.ref)
	require.NoError(t, err)
	rec, err := m.ApproveUpdate(ctx, pluginID, approvals.UpdateRequest{Ref: old.ref, Digest: review.Digest, Permissions: review.Permissions, AllowDowngrade: true}, "admin")
	require.NoError(t, err)
	assert.Equal(t, "0.1.0", rec.Version)

	newer := e.push("0.3.0", manifestYAML(t), goodSigner())
	review, err = m.ResolveUpdate(ctx, pluginID, newer.ref)
	require.NoError(t, err)
	for _, n := range review.Notices {
		assert.NotEqual(t, approvals.NoticeDowngrade, n.Kind)
	}
}
