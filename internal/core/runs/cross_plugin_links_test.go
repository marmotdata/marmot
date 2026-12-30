package runs

import (
	"context"
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// The hypervisor pipeline finds a virtual machine and knows the host name inside it; the containers pipeline finds the host of that name. The hypervisor links to it by building the MRN the containers pipeline gives it.
const (
	guestMRN = "mrn://asset/virtual-machine/proxmox/pve.101"
	hostMRN  = "mrn://asset/host/docker/media"
)

var (
	guest         = linkedAsset(guestMRN, "Virtual Machine", "Proxmox", map[string]interface{}{"vmid": 101})
	host          = linkedAsset(hostMRN, "Host", "Docker", map[string]interface{}{"engine_version": "29.1"})
	guestRunsHost = LineageInput{Source: guestMRN, Target: hostMRN, Type: "RUNS"}
)

func linkedAsset(m, assetType, provider string, metadata map[string]interface{}) CreateAssetInput {
	return CreateAssetInput{Name: m[len("mrn://asset/"):], MRN: &m, Type: assetType, Providers: []string{provider}, Metadata: metadata}
}

// hostNote is what the hypervisor adds to the host itself, attach-only.
func hostNote() CreateAssetInput {
	note := linkedAsset(hostMRN, "Host", "Docker", map[string]interface{}{"guest_id": "pve.101"})
	note.AttachOnly = true
	return note
}

func (e *attachEnv) runSource(t *testing.T, source string, assets []CreateAssetInput, edges ...LineageInput) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRun(ctx, source+"-pipeline", source, "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(sending(ctx, assets), run.RunID, assets, edges, nil, nil, nil, source+"-pipeline", source)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return response
}

func (e *attachEnv) linked(t *testing.T) bool {
	t.Helper()
	exists, err := e.lineage.EdgeExists(context.Background(), guestMRN, hostMRN)
	require.NoError(t, err)
	return exists
}

// linkShapes are the two ways to send a link to an asset another plugin owns: the edge alone, or the edge with an attach-only asset that adds details to the target.
var linkShapes = []struct {
	name   string
	assets []CreateAssetInput
}{
	{"edge alone", []CreateAssetInput{guest}},
	{"edge and attach-only asset", []CreateAssetInput{guest, hostNote()}},
}

func TestCrossPluginLink_AppearsOnTheLinkingPluginsNextRunAfterTheTarget(t *testing.T) {
	t.Parallel()
	for _, shape := range linkShapes {
		t.Run(shape.name, func(t *testing.T) {
			e := newAttachEnv(t)

			first := e.runSource(t, "proxmox", shape.assets, guestRunsHost)
			assert.Equal(t, StatusCreated, first.Assets[0].Status, "the plugin's own asset lands whatever becomes of the link")
			require.Len(t, first.Lineage, 1)
			assert.Equal(t, StatusWaiting, first.Lineage[0].Status)
			assert.Nil(t, e.find(t, hostMRN), "neither the edge nor the attach-only asset leaves a stub")
			assert.False(t, e.linked(t))

			e.runSource(t, "docker", []CreateAssetInput{host})
			require.NotNil(t, e.find(t, hostMRN))
			assert.False(t, e.linked(t), "Marmot does not keep the refused edge for later")

			again := e.runSource(t, "proxmox", shape.assets, guestRunsHost)
			assert.Contains(t, []string{StatusCreated, StatusUpdated}, again.Lineage[0].Status)
			assert.True(t, e.linked(t))
		})
	}
}

func TestCrossPluginLink_IsThereAtOnceWhenTheTargetCameFirst(t *testing.T) {
	t.Parallel()
	for _, shape := range linkShapes {
		t.Run(shape.name, func(t *testing.T) {
			e := newAttachEnv(t)
			e.runSource(t, "docker", []CreateAssetInput{host})

			first := e.runSource(t, "proxmox", shape.assets, guestRunsHost)
			assert.Equal(t, StatusCreated, first.Lineage[0].Status)
			assert.True(t, e.linked(t))

			// The target's own plugin runs again without knowing of the link, which stays.
			e.runSource(t, "docker", []CreateAssetInput{host})
			assert.True(t, e.linked(t))
		})
	}
}

func TestCrossPluginLink_AloneGoesWithItsTargetAndComesBackWithIt(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.runSource(t, "docker", []CreateAssetInput{host})
	e.runSource(t, "proxmox", []CreateAssetInput{guest}, guestRunsHost)
	require.True(t, e.linked(t))

	gone := e.runSource(t, "docker", nil)
	assert.Equal(t, []string{hostMRN}, gone.StaleEntitiesRemoved)
	assert.Nil(t, e.find(t, hostMRN), "an edge does not keep its target in the catalog")
	assert.False(t, e.linked(t))
	assert.NotNil(t, e.find(t, guestMRN))

	e.runSource(t, "proxmox", []CreateAssetInput{guest}, guestRunsHost)
	assert.Nil(t, e.find(t, hostMRN))

	e.runSource(t, "docker", []CreateAssetInput{host})
	e.runSource(t, "proxmox", []CreateAssetInput{guest}, guestRunsHost)
	assert.True(t, e.linked(t))
}

func TestCrossPluginLink_WithAnAttachOnlyAssetGoesOnTheLinkingPluginsNextRun(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.runSource(t, "docker", []CreateAssetInput{host})
	e.runSource(t, "proxmox", []CreateAssetInput{guest, hostNote()}, guestRunsHost)

	// The host's own plugin withdraws, and what the hypervisor attached holds the asset and its link until the hypervisor runs.
	gone := e.runSource(t, "docker", nil)
	assert.Equal(t, []string{hostMRN}, gone.StaleContributionsWithdrawn)
	left := e.find(t, hostMRN)
	require.NotNil(t, left)
	assert.NotContains(t, left.Metadata, "engine_version")
	assert.True(t, e.linked(t))

	next := e.runSource(t, "proxmox", []CreateAssetInput{guest, hostNote()}, guestRunsHost)
	assert.Equal(t, []string{hostMRN}, next.StaleEntitiesRemoved)
	assert.Equal(t, StatusWaiting, next.Lineage[0].Status)
	assert.Nil(t, e.find(t, hostMRN))
	assert.False(t, e.linked(t))
	assert.NotNil(t, e.find(t, guestMRN))
}

// A zone is part of the name, so a link built without one does not reach a host whose pipeline has one.
func TestCrossPluginLink_MissesATargetInAZoneItDoesNotName(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	zoned := mrn.Asset("Host", "Docker", "media").WithZone("home").String()
	e.runSource(t, "docker", []CreateAssetInput{linkedAsset(zoned, "Host", "Docker", nil)})

	missed := e.runSource(t, "proxmox", []CreateAssetInput{guest}, guestRunsHost)
	assert.Equal(t, StatusWaiting, missed.Lineage[0].Status)
	assert.Nil(t, e.find(t, hostMRN))

	named := e.runSource(t, "proxmox", []CreateAssetInput{guest}, LineageInput{Source: guestMRN, Target: zoned, Type: "RUNS"})
	assert.Equal(t, StatusCreated, named.Lineage[0].Status)
}

func TestCrossPluginLink_WaitingIsToldApartFromAFailure(t *testing.T) {
	t.Parallel()
	const brokenMRN = "mrn://asset/host/docker/broken"
	broken := linkedAsset(brokenMRN, "Host", "Docker", nil)
	broken.Providers = nil

	for _, tc := range []struct {
		name   string
		target string
		want   string
	}{
		{"nobody describes the target yet", hostMRN, StatusWaiting},
		{"this run sent the target and could not write it", brokenMRN, StatusFailed},
		{"the target is no asset", "mrn://team/platform", StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAttachEnv(t)
			ctx := context.Background()
			run, err := e.service.StartRun(ctx, "proxmox-pipeline", "proxmox", "tester", plugin.RawPluginConfig{})
			require.NoError(t, err)
			response, err := e.service.ProcessEntities(ctx, run.RunID, []CreateAssetInput{guest, broken}, []LineageInput{{Source: guestMRN, Target: tc.target, Type: "RUNS"}}, nil, nil, nil, "proxmox-pipeline", "proxmox")
			require.NoError(t, err)
			require.Len(t, response.Lineage, 1)
			assert.Equal(t, tc.want, response.Lineage[0].Status)

			entities, _, err := e.service.ListRunEntities(ctx, run.ID, "lineage", tc.want, 10, 0)
			require.NoError(t, err)
			assert.Len(t, entities, 1, "the run's entities say the same")
		})
	}
}
