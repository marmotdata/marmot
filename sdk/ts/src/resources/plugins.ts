import type { Transport } from "../_http.js";
import type {
  ApproveCommunityPluginRequest,
  CommunityAllowanceNeedsRequest,
  CommunityAllowancesRequest,
  CommunityPluginAllowanceNeeds,
  CommunityPluginAllowances,
  CommunityPluginRecord,
  CommunityPluginReview,
  CommunityPluginSignInsResponse,
  CommunityPluginsResponse,
  CommunityRegistryResponse,
  UpdateCommunityPluginRequest,
} from "../_models.js";
import { API_PREFIX } from "./index.js";

const COMMUNITY = `${API_PREFIX}/plugins/community`;

/** Splits a community plugin ID, namespace/name, into its escaped path segments. */
function idPath(id: string): string {
  const [namespace, name, ...rest] = id.split("/");
  if (!namespace || !name || rest.length > 0) {
    throw new Error(`A community plugin ID is namespace/name, not ${JSON.stringify(id)}`);
  }
  return `${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`;
}

/** Community plugins: reviewing, approving, updating and removing them, and what each pipeline's owner allowed them. */
export class PluginsResource {
  constructor(private readonly transport: Transport) {}

  /** The approved community plugins and whether the server can run community plugins. */
  async community(): Promise<CommunityPluginsResponse> {
    return this.transport.get<CommunityPluginsResponse>(COMMUNITY);
  }

  /** The community plugins in the plugin registry. */
  async communityRegistry(): Promise<CommunityRegistryResponse> {
    return this.transport.get<CommunityRegistryResponse>(`${COMMUNITY}/registry`);
  }

  /** Reviews a plugin, namespace/name from the registry or an image with the GitHub repository that signs it, without running it. */
  async resolveCommunity(ref: string, identity?: string): Promise<CommunityPluginReview> {
    return this.transport.post<CommunityPluginReview>(`${COMMUNITY}/resolve`, {
      ref,
      ...(identity ? { identity } : {}),
    });
  }

  /** Approves exactly what a review showed; the server refuses if the plugin changed since. */
  async approveCommunity(req: ApproveCommunityPluginRequest): Promise<CommunityPluginRecord> {
    return this.transport.post<CommunityPluginRecord>(COMMUNITY, req);
  }

  /** Reviews an update: the registry's latest version, or the image named. */
  async resolveCommunityUpdate(id: string, ref?: string): Promise<CommunityPluginReview> {
    return this.transport.post<CommunityPluginReview>(
      `${COMMUNITY}/${idPath(id)}/update/resolve`,
      ref ? { ref } : {},
    );
  }

  /** Approves exactly the update a review showed. */
  async updateCommunity(
    id: string,
    req: UpdateCommunityPluginRequest,
  ): Promise<CommunityPluginRecord> {
    return this.transport.post<CommunityPluginRecord>(`${COMMUNITY}/${idPath(id)}/update`, req);
  }

  /** Removes a plugin's approval and every pipeline's allowances for it. */
  async removeCommunity(id: string): Promise<void> {
    await this.transport.delete(`${COMMUNITY}/${idPath(id)}`);
  }

  /** The enabled approvals a runner verifies community plugins against. */
  async approvedCommunity(): Promise<CommunityPluginRecord[]> {
    return this.transport.get<CommunityPluginRecord[]>(`${COMMUNITY}/approved`);
  }

  /** What a pipeline's owner allowed a community plugin. */
  async communityAllowances(
    pipeline: string,
    pluginId: string,
  ): Promise<CommunityPluginAllowances> {
    return this.transport.get<CommunityPluginAllowances>(`${COMMUNITY}/allowances`, {
      pipeline,
      plugin_id: pluginId,
    });
  }

  /** Allows a pipeline's community plugin to reach the private endpoints and local paths named. */
  async confirmCommunityAllowances(
    req: CommunityAllowancesRequest,
  ): Promise<CommunityPluginAllowances> {
    return this.transport.post<CommunityPluginAllowances>(`${COMMUNITY}/allowances`, req);
  }

  /** Takes allowances away from a pipeline's community plugin. */
  async revokeCommunityAllowances(
    req: CommunityAllowancesRequest,
  ): Promise<CommunityPluginAllowances> {
    return this.transport.post<CommunityPluginAllowances>(`${COMMUNITY}/allowances/revoke`, req);
  }

  /** The private endpoints, Unix sockets and local paths a pipeline's settings point a community plugin at that its owner has not allowed yet. */
  async communityAllowanceNeeds(
    req: CommunityAllowanceNeedsRequest,
  ): Promise<CommunityPluginAllowanceNeeds> {
    return this.transport.post<CommunityPluginAllowanceNeeds>(`${COMMUNITY}/allowances/needs`, req);
  }

  /** The one-click OAuth sign-ins a community plugin declares, and the redirect URI to register with the provider. */
  async communitySignIns(id: string): Promise<CommunityPluginSignInsResponse> {
    return this.transport.get<CommunityPluginSignInsResponse>(
      `${COMMUNITY}/${idPath(id)}/sign-ins`,
    );
  }

  /** Registers the OAuth app for the sign-in that writes `field`. The secret is stored encrypted and never returned. */
  async setCommunityOAuthApp(
    id: string,
    field: string,
    clientId: string,
    clientSecret: string,
  ): Promise<void> {
    await this.transport.put(
      `${COMMUNITY}/${idPath(id)}/sign-ins/${encodeURIComponent(field)}/app`,
      { client_id: clientId, client_secret: clientSecret },
    );
  }

  /** Removes the OAuth app of a sign-in and every connection made through it. */
  async deleteCommunityOAuthApp(id: string, field: string): Promise<void> {
    await this.transport.delete(
      `${COMMUNITY}/${idPath(id)}/sign-ins/${encodeURIComponent(field)}/app`,
    );
  }
}
