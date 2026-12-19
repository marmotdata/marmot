// Community plugins: the types the server answers with and the calls the console makes. Approving, updating and removing need the plugins:manage permission (administrators); reading needs ingestion:view, and a pipeline's allowances ingestion:manage.
import { fetchApi } from '#lib/api.ts';
import { parseApiError } from '#lib/stores/toast.ts';
import type { PermissionGrowth, Permissions } from './permissions';

export type { PermissionGrowth, Permissions } from './permissions';

/** The state of community plugins on this server. */
export interface CommunityStatus {
	enabled: boolean;
	ready: boolean;
	reason?: string;
	sandbox_level?: string;
	sandbox_reason?: string;
	minimum_level: string;
	resource_limits?: string;
	resource_limits_reason?: string;
	platform: string;
	docker_command?: string;
	registry_url: string;
}

/** An approved community plugin. */
export interface CommunityRecord {
	id: string;
	version: string;
	digest: string;
	oci_repository: string;
	source_repository: string;
	signer_workflow: string;
	owner_id: string;
	repository_id: string;
	tier: string;
	permissions: Permissions;
	manifest: string;
	enabled: boolean;
	disabled_reason?: string;
	approved_by: string;
	approved_at: string;
	updated_at: string;
}

export interface RegistryVersion {
	version: string;
	digest: string;
	released?: string;
	marmot_version?: string;
}

/** One plugin in the registry's listing. */
export interface RegistryEntry {
	namespace: string;
	name: string;
	display_name?: string;
	description?: string;
	tier: string;
	rank?: number;
	repository: { url: string; id: string | number; owner_id: string | number };
	oci: string;
	identity: { issuer: string; signer_workflow: string; source_repository: string };
	versions: RegistryVersion[];
	status: { state: string; problems?: string[]; new_publisher?: boolean };
}

/** The registry's listing, with the plugins whose latest version this server's operator does not allow. */
export interface RegistryListing {
	plugins: RegistryEntry[];
	not_allowed: string[];
}

/** Something worth a second look before approving, by kind so the console can say it in the reader's language. */
export interface ReviewNotice {
	kind: string;
	value?: string;
	detail?: string;
}

/** Everything shown before approving a plugin or an update, worked out without running it. */
export interface CommunityReview {
	id: string;
	namespace: string;
	name: string;
	display_name?: string;
	description?: string;
	version: string;
	digest: string;
	oci_repository: string;
	repository: { name: string; url: string; id: string; owner_id: string };
	workflow: string;
	tier: string;
	signature_verified: boolean;
	permissions: Permissions;
	lines: string[];
	warnings: string[];
	notices: ReviewNotice[];
	installed?: CommunityRecord;
	growth?: PermissionGrowth;
	manifest: string;
}

/** A private endpoint, Unix socket or local path a pipeline's settings name that its owner has not allowed yet. */
export interface AllowanceNeed {
	kind: 'host' | 'path';
	value: string;
	write?: boolean;
}

export interface AllowanceNeeds {
	needs: AllowanceNeed[];
	/** False when the operator lets no pipeline reach a private endpoint, so a host need cannot be allowed. */
	private_hosts_allowed: boolean;
}

/** One of a plugin's one-click sign-ins and whether an administrator registered its OAuth app. */
export interface CommunitySignIn {
	token_field: string;
	authorize_url: string;
	token_url: string;
	scopes: string[];
	configured: boolean;
	client_id?: string;
	problem?: string;
}

export interface CommunitySignIns {
	redirect_uri: string;
	sign_ins: CommunitySignIn[];
}

/** Thrown when the server has no community plugin manager (503 with no reason), so pages show a calm state. */
export class CommunityUnavailableError extends Error {}

/** Thrown when the viewer's role may not see community plugins, so pages show the plain no-access state. */
export class CommunityForbiddenError extends Error {}

async function failure(res: Response): Promise<Error> {
	return new Error((await parseApiError(res)).message);
}

async function json<T>(res: Response): Promise<T> {
	if (!res.ok) throw await failure(res);
	return res.json() as Promise<T>;
}

function post(body: unknown): RequestInit {
	return { method: 'POST', body: JSON.stringify(body) };
}

function pluginPath(id: string): string {
	const [namespace, name] = id.split('/');
	return `/plugins/community/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`;
}

/** Who publishes a community plugin: the namespace of its namespace/name ID. */
export function communityOwner(id: string): string {
	return id.split('/')[0];
}

/** Whether a plugin ID names a community plugin: namespace/name, where core IDs have no slash. */
export function isCommunityId(id: string): boolean {
	return id.includes('/');
}

export async function listCommunity(): Promise<{
	status: CommunityStatus;
	plugins: CommunityRecord[];
}> {
	const res = await fetchApi('/plugins/community');
	if (res.status === 503) throw new CommunityUnavailableError((await parseApiError(res)).message);
	if (res.status === 403) throw new CommunityForbiddenError();
	return json(res);
}

export async function communityRegistry(): Promise<RegistryListing> {
	return json(await fetchApi('/plugins/community/registry'));
}

/** Reviews a plugin from the registry (namespace/name) or from an image with the repository that signs it. */
export async function resolveCommunity(ref: string, identity = ''): Promise<CommunityReview> {
	return json(await fetchApi('/plugins/community/resolve', post({ ref, identity })));
}

export async function approveCommunity(review: CommunityReview, ref: string, identity = '') {
	return json<CommunityRecord>(
		await fetchApi(
			'/plugins/community',
			post({ ref, identity, digest: review.digest, permissions: review.permissions })
		)
	);
}

/** Reviews the registry's latest version of an approved plugin, or ref for one approved from its image. */
export async function resolveCommunityUpdate(id: string, ref = ''): Promise<CommunityReview> {
	return json(await fetchApi(`${pluginPath(id)}/update/resolve`, post({ ref })));
}

/** Approves an update exactly as reviewed; a version that is not newer goes through only when the review said so and the administrator approved it from there. */
export async function updateCommunity(id: string, review: CommunityReview, ref = '') {
	const downgrade = review.notices.some((n) => n.kind === 'downgrade');
	return json<CommunityRecord>(
		await fetchApi(
			`${pluginPath(id)}/update`,
			post({
				ref,
				digest: review.digest,
				permissions: review.permissions,
				allow_downgrade: downgrade
			})
		)
	);
}

export async function removeCommunity(id: string): Promise<void> {
	const res = await fetchApi(pluginPath(id), { method: 'DELETE' });
	if (!res.ok) throw await failure(res);
}

/** What the pipeline's settings point the plugin at that its owner still has to allow. */
export async function allowanceNeeds(
	pipeline: string,
	pluginId: string,
	config: Record<string, unknown>
): Promise<AllowanceNeeds> {
	return json(
		await fetchApi(
			'/plugins/community/allowances/needs',
			post({ pipeline, plugin_id: pluginId, config })
		)
	);
}

/** Allows a pipeline's plugin to reach the endpoints and paths named. */
export async function confirmAllowances(
	pipeline: string,
	pluginId: string,
	needs: AllowanceNeed[]
) {
	const hosts = needs.filter((n) => n.kind === 'host').map((n) => n.value);
	const paths = needs.filter((n) => n.kind === 'path').map((n) => n.value);
	return json(
		await fetchApi(
			'/plugins/community/allowances',
			post({ pipeline, plugin_id: pluginId, hosts, paths })
		)
	);
}

export async function communitySignIns(id: string): Promise<CommunitySignIns> {
	return json(await fetchApi(`${pluginPath(id)}/sign-ins`));
}

export async function setSignInApp(
	id: string,
	field: string,
	clientId: string,
	clientSecret: string
): Promise<void> {
	const res = await fetchApi(`${pluginPath(id)}/sign-ins/${encodeURIComponent(field)}/app`, {
		method: 'PUT',
		body: JSON.stringify({ client_id: clientId, client_secret: clientSecret })
	});
	if (!res.ok) throw await failure(res);
}

export async function removeSignInApp(id: string, field: string): Promise<void> {
	const res = await fetchApi(`${pluginPath(id)}/sign-ins/${encodeURIComponent(field)}/app`, {
		method: 'DELETE'
	});
	if (!res.ok) throw await failure(res);
}

/** The newest version the registry lists for an entry. */
export function latestVersion(entry: RegistryEntry | undefined): RegistryVersion | undefined {
	return entry?.versions.reduce<RegistryVersion | undefined>(
		(best, v) => (!best || compareVersions(v.version, best.version) > 0 ? v : best),
		undefined
	);
}

/** Compares two semantic versions without their leading v; pre-releases sort before their release. */
export function compareVersions(a: string, b: string): number {
	const [ca, pa = ''] = a.replace(/^v/, '').split('-', 2);
	const [cb, pb = ''] = b.replace(/^v/, '').split('-', 2);
	const na = ca.split('.').map(Number);
	const nb = cb.split('.').map(Number);
	for (let i = 0; i < 3; i++) {
		const d = (na[i] ?? 0) - (nb[i] ?? 0);
		if (d) return d;
	}
	if (pa === pb) return 0;
	if (!pa) return 1;
	if (!pb) return -1;
	return pa.localeCompare(pb);
}

/** The docs section on community plugins and the settings that govern them. */
export const COMMUNITY_DOCS = 'https://marmotdata.io/docs/Configure#community-plugins';

/** What best-effort plugin limits mean and how to get exact ones. */
export const BEST_EFFORT_LIMITS_DOCS =
	'https://marmotdata.io/docs/Configure/install-community-plugins#best-effort-limits';

/** The release notes of a plugin version, on the GitHub repository that builds it. */
export function changelogUrl(repository: string, version: string): string {
	return `https://github.com/${repository}/releases/tag/v${version}`;
}
