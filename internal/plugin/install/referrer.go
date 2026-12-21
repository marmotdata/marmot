package install

import (
	"context"
	"encoding/json"
	"fmt"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Media types of the info referrer each plugin release attaches to its image index.
const (
	// InfoArtifactType identifies the referrer holding a release's metadata and README.
	InfoArtifactType = "application/vnd.marmot.plugin.info.v1+json"
	// MetadataMediaType is the layer holding the plugin's --dump-metadata output.
	MetadataMediaType = "application/vnd.marmot.plugin.metadata.v1+json"
)

// maxMetadataBytes bounds what is read of a referrer manifest or metadata layer; real metadata is tens of kilobytes.
const maxMetadataBytes = 1 << 20

// FetchSummary reads the summary of the release of a core plugin whose image index has digest, from the metadata.json its release workflow attached as an info referrer. Only a digest Marmot already trusts, from the signed index or this release's pins, is ever asked about, and the result is display text for the gallery: the settings form and the code still come from the installed binary.
func FetchSummary(ctx context.Context, opts Options, name, digest string) (Summary, error) {
	manifest, err := CoreManifest()
	if err != nil {
		return Summary{}, err
	}
	repo, err := opts.repository(opts.registry(manifest) + "/" + name)
	if err != nil {
		return Summary{}, err
	}
	return summaryFrom(ctx, repo, name, digest)
}

// summaryFrom reads the summary of name@digest from the info referrers of that image index in store.
func summaryFrom(ctx context.Context, store interface {
	content.ReadOnlyGraphStorage
	content.Resolver
}, name, digest string) (Summary, error) {
	subject, err := store.Resolve(ctx, digest)
	if err != nil {
		return Summary{}, fmt.Errorf("resolving %s@%s: %w", name, digest, err)
	}
	referrers, err := registry.Referrers(ctx, store, subject, InfoArtifactType)
	if err != nil {
		return Summary{}, fmt.Errorf("listing the info of %s@%s: %w", name, digest, err)
	}
	for _, ref := range referrers {
		if meta, err := metadataFrom(ctx, store, ref); err == nil && meta.ID == name {
			return Summarise(*meta), nil
		}
	}
	return Summary{}, fmt.Errorf("%s@%s has no metadata attached", name, digest)
}

// metadataFrom reads the plugin metadata layer of one info referrer.
func metadataFrom(ctx context.Context, target content.Fetcher, ref ocispec.Descriptor) (*pluginsdk.Meta, error) {
	if ref.Size > maxMetadataBytes {
		return nil, fmt.Errorf("referrer manifest is %d bytes", ref.Size)
	}
	data, err := content.FetchAll(ctx, target, ref)
	if err != nil {
		return nil, err
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	for _, layer := range m.Layers {
		if layer.MediaType != MetadataMediaType || layer.Size > maxMetadataBytes {
			continue
		}
		body, err := content.FetchAll(ctx, target, layer)
		if err != nil {
			return nil, err
		}
		var meta pluginsdk.Meta
		if err := json.Unmarshal(body, &meta); err != nil {
			return nil, err
		}
		return &meta, nil
	}
	return nil, fmt.Errorf("no metadata layer")
}
