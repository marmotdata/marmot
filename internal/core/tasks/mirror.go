package tasks

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// mirrorWriter is who the catalog says describes the assets that stand for tasks.
const mirrorWriter = "agents"

// ErrAssetTaken is returned when the asset that should stand for a task was made by someone else, or stands for another task.
var ErrAssetTaken = errors.New("the asset that should stand for this task is not its own")

// MirrorAssets is what AssetMirror needs of the catalog. The asset service implements it.
type MirrorAssets interface {
	Create(ctx context.Context, input asset.CreateInput) (*asset.Asset, error)
	GetByMRN(ctx context.Context, mrn string) (*asset.Asset, error)
	GetByIDs(ctx context.Context, ids []string) ([]*asset.Asset, error)
	Delete(ctx context.Context, id string) error
	Contributions(ctx context.Context, assetID string) ([]asset.Contribution, error)
	Contribute(ctx context.Context, assetID, writer, role string, fields asset.ContributionFields, skipNotification bool) (*asset.Asset, error)
	Withdraw(ctx context.Context, assetID, writer string) (bool, error)
	AssetIDsByWriter(ctx context.Context, writer string) ([]string, error)
}

// AssetMirror is Mirror over the asset service: an Agent asset for each task, described by a contribution of its own, so what people add to the asset stays theirs.
type AssetMirror struct{ assets MirrorAssets }

var _ Mirror = (*AssetMirror)(nil)

// NewAssetMirror returns a Mirror that keeps its assets in assets.
func NewAssetMirror(assets MirrorAssets) *AssetMirror { return &AssetMirror{assets: assets} }

// Ensure implements Mirror. It writes only when the asset does not already say what a does.
func (m *AssetMirror) Ensure(ctx context.Context, a AgentAsset) (string, error) {
	found, err := m.find(ctx, a.TaskID)
	if errors.Is(err, asset.ErrAssetNotFound) {
		made, createErr := m.create(ctx, a)
		if !errors.Is(createErr, asset.ErrAlreadyExists) {
			return made, createErr
		}
		// Another replica made it first
		found, err = m.find(ctx, a.TaskID)
	}
	if err != nil {
		return "", err
	}
	want := fieldsOf(a)
	if found.contributed && !found.asset.IsStub && says(found.asset, want) {
		return found.asset.ID, nil
	}
	// As a person's word, of which the latest counts: a name edited on the asset page gives way to the task's the next time the task is saved
	if _, err := m.assets.Contribute(ctx, found.asset.ID, mirrorWriter, asset.RoleManual, want, true); err != nil {
		return "", fmt.Errorf("updating a task's asset: %w", err)
	}
	return found.asset.ID, nil
}

func (m *AssetMirror) create(ctx context.Context, a AgentAsset) (string, error) {
	f, mrn := fieldsOf(a), asset.MarmotAgentMRN(a.TaskID)
	made, err := m.assets.Create(ctx, asset.CreateInput{
		Name: f.Name, MRN: &mrn, Type: f.Type, Providers: f.Providers, Metadata: f.Metadata,
		CreatedBy: mirrorWriter, Writer: mirrorWriter, Role: asset.RoleManual,
	})
	if err != nil {
		return "", fmt.Errorf("making a task's asset: %w", err)
	}
	return made.ID, nil
}

// Remove implements Mirror. An asset made for the task goes with it, along with what people added to it. One that existed before and had the task's merged into it only loses what the task said.
func (m *AssetMirror) Remove(ctx context.Context, taskID string) error {
	found, err := m.find(ctx, taskID)
	if errors.Is(err, asset.ErrAssetNotFound) || errors.Is(err, ErrAssetTaken) {
		return nil
	}
	if err != nil {
		return err
	}
	if found.asset.CreatedBy == mirrorWriter {
		if err := m.assets.Delete(ctx, found.asset.ID); err != nil && !errors.Is(err, asset.ErrAssetNotFound) {
			return fmt.Errorf("removing a task's asset: %w", err)
		}
		return nil
	}
	if _, err := m.assets.Withdraw(ctx, found.asset.ID, mirrorWriter); err != nil {
		return fmt.Errorf("withdrawing from a task's asset: %w", err)
	}
	return nil
}

// TaskIDs implements Mirror.
func (m *AssetMirror) TaskIDs(ctx context.Context) ([]string, error) {
	ids, err := m.assets.AssetIDsByWriter(ctx, mirrorWriter)
	if err != nil {
		return nil, fmt.Errorf("listing the assets of tasks: %w", err)
	}
	out := make([]string, 0, len(ids))
	for len(ids) > 0 {
		n := min(len(ids), asset.MaxBatchIDs)
		batch, err := m.assets.GetByIDs(ctx, ids[:n])
		if err != nil {
			return nil, fmt.Errorf("reading the assets of tasks: %w", err)
		}
		for _, a := range batch {
			if id := asset.MarmotAgentID(a); id != "" {
				out = append(out, id)
			}
		}
		ids = ids[n:]
	}
	return out, nil
}

type mirrored struct {
	asset *asset.Asset
	// contributed is whether the asset has what a task says about it on record.
	contributed bool
}

// find returns the task's asset, asset.ErrAssetNotFound when there is none and ErrAssetTaken when what answers to its MRN is not the task's.
func (m *AssetMirror) find(ctx context.Context, taskID string) (*mirrored, error) {
	a, err := m.assets.GetByMRN(ctx, asset.MarmotAgentMRN(taskID))
	if err != nil {
		return nil, fmt.Errorf("finding a task's asset: %w", err)
	}
	contributions, err := m.assets.Contributions(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading who describes a task's asset: %w", err)
	}
	for _, c := range contributions {
		if c.Writer == mirrorWriter {
			if c.Fields.Metadata[asset.MarmotAgentKey] != taskID {
				return nil, ErrAssetTaken
			}
			return &mirrored{asset: a, contributed: true}, nil
		}
	}
	// A stub is only a mention of the MRN. One this made without its contribution being recorded is finished now
	if a.IsStub || (a.CreatedBy == mirrorWriter && asset.MarmotAgentID(a) == taskID) {
		return &mirrored{asset: a}, nil
	}
	return nil, ErrAssetTaken
}

// The states an asset shows.
const (
	assetActive = "active"
	assetPaused = "paused"
)

func fieldsOf(a AgentAsset) asset.ContributionFields {
	state := assetPaused
	if a.Enabled {
		state = assetActive
	}
	return asset.ContributionFields{
		Name: &a.Name, Type: "Agent", Providers: []string{"Marmot"},
		Metadata: map[string]any{asset.MarmotAgentKey: a.TaskID, "trigger": a.Trigger, "state": state, "runs_as": a.RunsAs},
	}
}

// says reports whether a shows everything in f, whatever else people added to it.
func says(a *asset.Asset, f asset.ContributionFields) bool {
	shown := map[string]any{}
	for k := range f.Metadata {
		shown[k] = a.Metadata[k]
	}
	return a.Name != nil && *a.Name == *f.Name && maps.Equal(shown, f.Metadata)
}
