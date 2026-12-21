package marmot

import (
	"context"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/plugins"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// PluginUpdatesStatus reports every core plugin's version, available updates and the plugin index state.
type PluginUpdatesStatus = models.PluginUpdatesStatus

// PluginIndexStatus describes the stored plugin index and when it was last checked.
type PluginIndexStatus = models.PluginIndexStatus

// PluginVersionStatus is one core plugin's version and the versions it could move to.
type PluginVersionStatus = models.PluginVersionStatus

// PluginPublishedVersion is a published version of a plugin as it applies to this Marmot.
type PluginPublishedVersion = models.PluginPublishedVersion

// PluginAdvisory is a security advisory against a range of plugin versions.
type PluginAdvisory = models.PluginAdvisory

// PluginsService manages which version each core plugin runs at.
type PluginsService struct {
	gen *apiclient.Marmot
}

// Versions returns every core plugin's version, available updates and advisories.
func (s *PluginsService) Versions(ctx context.Context) (*PluginUpdatesStatus, error) {
	p := plugins.NewGetPluginVersionsParams().WithContext(ctx)
	resp, err := s.gen.Plugins.GetPluginVersions(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Check checks the plugin index for new versions and advisories now, and reports whether a newer index was found.
func (s *PluginsService) Check(ctx context.Context) (bool, error) {
	p := plugins.NewCheckPluginVersionsParams().WithContext(ctx)
	resp, err := s.gen.Plugins.CheckPluginVersions(p, nil)
	if err != nil {
		return false, mapErr(err)
	}
	return resp.Payload.Updated, nil
}

// SetVersion moves a core plugin to a version from the plugin index.
func (s *PluginsService) SetVersion(ctx context.Context, id, version string) error {
	p := plugins.NewSetPluginVersionParams().WithContext(ctx).WithID(id).WithRequest(&models.SetPluginVersionRequest{Version: version})
	_, err := s.gen.Plugins.SetPluginVersion(p, nil)
	return mapErr(err)
}

// Reset returns a core plugin to the version this Marmot release pins.
func (s *PluginsService) Reset(ctx context.Context, id string) error {
	p := plugins.NewResetPluginVersionParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Plugins.ResetPluginVersion(p, nil)
	return mapErr(err)
}

// Pin pins or unpins a core plugin at the version it runs.
func (s *PluginsService) Pin(ctx context.Context, id string, pinned bool) error {
	p := plugins.NewPinPluginVersionParams().WithContext(ctx).WithID(id).WithRequest(&models.PinPluginVersionRequest{Pinned: pinned})
	_, err := s.gen.Plugins.PinPluginVersion(p, nil)
	return mapErr(err)
}

// Rollback rolls a core plugin back to the version it ran before its last change, and pins it.
func (s *PluginsService) Rollback(ctx context.Context, id string) error {
	p := plugins.NewRollbackPluginVersionParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Plugins.RollbackPluginVersion(p, nil)
	return mapErr(err)
}

// PluginInfo is a plugin's metadata with what it catalogs and whether it is installed.
type PluginInfo = models.PluginInfo

// Install installs a core plugin on the server, so every replica has it, and returns its full metadata once it is installed.
func (s *PluginsService) Install(ctx context.Context, id string) (*PluginInfo, error) {
	p := plugins.NewInstallPluginParams().WithContext(ctx).WithID(id)
	resp, err := s.gen.Plugins.InstallPlugin(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Remove removes a core plugin from the server. It fails while a pipeline uses the plugin.
func (s *PluginsService) Remove(ctx context.Context, id string) error {
	p := plugins.NewRemovePluginParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Plugins.RemovePlugin(p, nil)
	return mapErr(err)
}

// CommunityPluginsResponse lists the approved community plugins and whether the server can run community plugins.
type CommunityPluginsResponse = models.CommunityPluginsResponse

// CommunityPluginRecord is one approved community plugin at its exact version and digest.
type CommunityPluginRecord = models.CommunityPluginRecord

// CommunityPluginReview is what an administrator reviews before approving a community plugin or an update.
type CommunityPluginReview = models.CommunityPluginReview

// CommunityPluginRepository is the GitHub repository that publishes and signs a community plugin.
type CommunityPluginRepository = models.CommunityPluginRepository

// CommunityRegistryEntry is one community plugin in the plugin registry.
type CommunityRegistryEntry = models.CommunityRegistryEntry

// CommunityPluginAllowances is what a pipeline's owner allowed one community plugin.
type CommunityPluginAllowances = models.CommunityPluginAllowances

// CommunityAllowancesRequest adds or takes away what one pipeline's owner allows one community plugin.
type CommunityAllowancesRequest = models.CommunityAllowancesRequest

// ApproveCommunityPluginRequest carries the exact digest and permissions an administrator reviewed.
type ApproveCommunityPluginRequest = models.ApproveCommunityPluginRequest

// UpdateCommunityPluginRequest carries the exact digest and permissions of the update an administrator reviewed.
type UpdateCommunityPluginRequest = models.UpdateCommunityPluginRequest

// Community lists the approved community plugins and the server's sandbox status.
func (s *PluginsService) Community(ctx context.Context) (*CommunityPluginsResponse, error) {
	resp, err := s.gen.Plugins.ListCommunityPlugins(plugins.NewListCommunityPluginsParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// CommunityRegistry lists the community plugins in the plugin registry.
func (s *PluginsService) CommunityRegistry(ctx context.Context) ([]*CommunityRegistryEntry, error) {
	resp, err := s.gen.Plugins.ListCommunityRegistry(plugins.NewListCommunityRegistryParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload.Plugins, nil
}

// ResolveCommunity reviews a community plugin, namespace/name from the registry or an image with the GitHub repository that signs it, without running it.
func (s *PluginsService) ResolveCommunity(ctx context.Context, ref, identity string) (*CommunityPluginReview, error) {
	p := plugins.NewResolveCommunityPluginParams().WithContext(ctx).WithRequest(&models.ResolveCommunityPluginRequest{Ref: ref, Identity: identity})
	resp, err := s.gen.Plugins.ResolveCommunityPlugin(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// ApproveCommunity approves exactly what a review showed; the server refuses if the plugin changed since.
func (s *PluginsService) ApproveCommunity(ctx context.Context, req *ApproveCommunityPluginRequest) (*CommunityPluginRecord, error) {
	resp, err := s.gen.Plugins.ApproveCommunityPlugin(plugins.NewApproveCommunityPluginParams().WithContext(ctx).WithRequest(req), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// ResolveCommunityUpdate reviews an update of an approved community plugin: the registry's latest version when ref is empty, or the image named.
func (s *PluginsService) ResolveCommunityUpdate(ctx context.Context, namespace, name, ref string) (*CommunityPluginReview, error) {
	p := plugins.NewResolveCommunityPluginUpdateParams().WithContext(ctx).WithNamespace(namespace).WithName(name).WithRequest(&models.ResolveCommunityUpdateRequest{Ref: ref})
	resp, err := s.gen.Plugins.ResolveCommunityPluginUpdate(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// UpdateCommunity approves exactly the update a review showed.
func (s *PluginsService) UpdateCommunity(ctx context.Context, namespace, name string, req *UpdateCommunityPluginRequest) (*CommunityPluginRecord, error) {
	p := plugins.NewUpdateCommunityPluginParams().WithContext(ctx).WithNamespace(namespace).WithName(name).WithRequest(req)
	resp, err := s.gen.Plugins.UpdateCommunityPlugin(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// RemoveCommunity removes a community plugin's approval and every pipeline's allowances for it.
func (s *PluginsService) RemoveCommunity(ctx context.Context, namespace, name string) error {
	_, err := s.gen.Plugins.RemoveCommunityPlugin(plugins.NewRemoveCommunityPluginParams().WithContext(ctx).WithNamespace(namespace).WithName(name), nil)
	return mapErr(err)
}

// ApprovedCommunity lists the enabled approvals a runner verifies community plugins against before running them.
func (s *PluginsService) ApprovedCommunity(ctx context.Context) ([]*CommunityPluginRecord, error) {
	resp, err := s.gen.Plugins.ListApprovedCommunityPlugins(plugins.NewListApprovedCommunityPluginsParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// CommunityAllowances returns what a pipeline's owner allowed a community plugin.
func (s *PluginsService) CommunityAllowances(ctx context.Context, pipeline, pluginID string) (*CommunityPluginAllowances, error) {
	p := plugins.NewGetCommunityPluginAllowancesParams().WithContext(ctx).WithPipeline(pipeline).WithPluginID(pluginID)
	resp, err := s.gen.Plugins.GetCommunityPluginAllowances(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// ConfirmCommunityAllowances allows a pipeline's community plugin to reach the private endpoints and local paths named.
func (s *PluginsService) ConfirmCommunityAllowances(ctx context.Context, req *CommunityAllowancesRequest) (*CommunityPluginAllowances, error) {
	resp, err := s.gen.Plugins.ConfirmCommunityPluginAllowances(plugins.NewConfirmCommunityPluginAllowancesParams().WithContext(ctx).WithRequest(req), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// RevokeCommunityAllowances takes allowances away from a pipeline's community plugin.
func (s *PluginsService) RevokeCommunityAllowances(ctx context.Context, req *CommunityAllowancesRequest) (*CommunityPluginAllowances, error) {
	resp, err := s.gen.Plugins.RevokeCommunityPluginAllowances(plugins.NewRevokeCommunityPluginAllowancesParams().WithContext(ctx).WithRequest(req), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// CommunityAllowanceNeedsRequest is a pipeline's settings to check for what its owner still has to allow.
type CommunityAllowanceNeedsRequest = models.CommunityAllowanceNeedsRequest

// CommunityPluginAllowanceNeeds is what a pipeline's settings point a community plugin at that its owner has not allowed yet.
type CommunityPluginAllowanceNeeds = models.CommunityPluginAllowanceNeeds

// CommunityAllowanceNeeds lists the private endpoints, Unix sockets and local paths a pipeline's settings point a community plugin at that its owner has not allowed yet.
func (s *PluginsService) CommunityAllowanceNeeds(ctx context.Context, req *CommunityAllowanceNeedsRequest) (*CommunityPluginAllowanceNeeds, error) {
	resp, err := s.gen.Plugins.ListCommunityPluginAllowanceNeeds(plugins.NewListCommunityPluginAllowanceNeedsParams().WithContext(ctx).WithRequest(req), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// CommunityPluginSignIn is one one-click OAuth sign-in a community plugin declares, and whether an administrator registered an OAuth app for it.
type CommunityPluginSignIn = models.CommunityPluginSignIn

// CommunityPluginSignInsResponse lists a community plugin's one-click sign-ins and the redirect URI to register with the provider.
type CommunityPluginSignInsResponse = models.CommunityPluginSignInsResponse

// CommunitySignIns lists the one-click OAuth sign-ins a community plugin declares.
func (s *PluginsService) CommunitySignIns(ctx context.Context, namespace, name string) (*CommunityPluginSignInsResponse, error) {
	resp, err := s.gen.Plugins.ListCommunityPluginSignIns(plugins.NewListCommunityPluginSignInsParams().WithContext(ctx).WithNamespace(namespace).WithName(name), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// SetCommunityOAuthApp registers the OAuth app for the sign-in of a community plugin that writes field. The secret is stored encrypted and never returned.
func (s *PluginsService) SetCommunityOAuthApp(ctx context.Context, namespace, name, field, clientID, clientSecret string) error {
	p := plugins.NewSetCommunityPluginOAuthAppParams().WithContext(ctx).WithNamespace(namespace).WithName(name).WithField(field).
		WithBody(&models.CommunityPluginOAuthAppRequest{ClientID: clientID, ClientSecret: clientSecret})
	_, err := s.gen.Plugins.SetCommunityPluginOAuthApp(p, nil)
	return mapErr(err)
}

// DeleteCommunityOAuthApp removes the OAuth app of a community plugin's sign-in and every connection made through it.
func (s *PluginsService) DeleteCommunityOAuthApp(ctx context.Context, namespace, name, field string) error {
	p := plugins.NewDeleteCommunityPluginOAuthAppParams().WithContext(ctx).WithNamespace(namespace).WithName(name).WithField(field)
	_, err := s.gen.Plugins.DeleteCommunityPluginOAuthApp(p, nil)
	return mapErr(err)
}
