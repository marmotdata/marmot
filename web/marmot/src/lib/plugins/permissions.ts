// Plain-language lines for what a community plugin may do, built from the permissions its signed image declares. Every screen that shows a plugin's permissions (the install review, an update, a row's details) goes through permissionLines, so a rule reads the same everywhere. Kept free of API and SvelteKit imports so it can be tested on its own.
import { m } from '#lib/paraglide/messages.js';

export interface NetworkRule {
	host?: string;
	port?: number;
	from_config?: string;
	port_from_config?: string;
	default_port?: number;
	/** Any host on the public internet, on port or on every port when it names none. */
	any_public_host?: boolean;
}

export interface FileRule {
	from_config: string;
	access?: string;
}

export interface HostSignIn {
	type: string;
	authorize_url?: string;
	token_url?: string;
	scopes?: string[];
	token_field?: string;
}

/** What a plugin expects to need at its peak, when its author declares it. */
export interface Resources {
	memory?: string;
	processes?: number;
}

export interface Permissions {
	network?: NetworkRule[];
	files?: FileRule[];
	capabilities?: string[];
	sign_in?: HostSignIn[];
	resources?: Resources;
}

/** What a new version asks for beyond the approved one, as the server works it out. */
export interface PermissionGrowth {
	network?: NetworkRule[];
	files?: FileRule[];
	capabilities?: string[];
	sign_in?: HostSignIn[];
	resources?: Resources;
	tools_changed?: boolean;
	triggers_changed?: boolean;
}

export type PermissionKind = 'network' | 'files' | 'capability' | 'sign_in' | 'resources';

export interface PermissionLine {
	kind: PermissionKind;
	text: string;
	/** The exact rule as the manifest writes it, for "Show details". */
	rule: string;
}

/** The order capabilities are listed in, as the SDK lists them. */
const CAPABILITY_ORDER = [
	'documentation',
	'statistics',
	'run_history',
	'glossary',
	'zone_bindings',
	'data_preview',
	'query',
	'tools',
	'triggers',
	'workload_identity'
];

function networkLine(rule: NetworkRule): string {
	if (rule.any_public_host)
		return rule.port
			? m.community_perm_network_any_public_host_port({ port: rule.port })
			: m.community_perm_network_any_public_host();
	if (rule.host?.startsWith('*.'))
		return m.community_perm_network_wildcard({ domain: rule.host.slice(2), port: rule.port ?? 0 });
	if (rule.host) return m.community_perm_network_host({ host: rule.host, port: rule.port ?? 0 });
	if (rule.port) return m.community_perm_network_config_port({ port: rule.port });
	if (rule.port_from_config && rule.default_port)
		return m.community_perm_network_config_any_port_default({ port: rule.default_port });
	if (rule.port_from_config) return m.community_perm_network_config_any_port();
	if (rule.default_port)
		return m.community_perm_network_config_default({ port: rule.default_port });
	return m.community_perm_network_config();
}

function capabilityLine(capability: string, pipeline?: string): string {
	switch (capability) {
		case 'documentation':
			return m.community_perm_cap_documentation();
		case 'statistics':
			return m.community_perm_cap_statistics();
		case 'run_history':
			return m.community_perm_cap_run_history();
		case 'glossary':
			return m.community_perm_cap_glossary();
		case 'zone_bindings':
			return m.community_perm_cap_zone_bindings();
		case 'data_preview':
			return m.community_perm_cap_data_preview();
		case 'query':
			return m.community_perm_cap_query();
		case 'tools':
			return m.community_perm_cap_tools();
		case 'triggers':
			return m.community_perm_cap_triggers();
		case 'workload_identity':
			return pipeline
				? m.community_perm_cap_identity_pipeline({ pipeline })
				: m.community_perm_cap_identity();
		default:
			return m.community_perm_cap_other({ name: capability.replaceAll('_', ' ') });
	}
}

/** The host an OAuth sign-in sends people to, which names the service better than anything else the manifest has. */
export function signInProvider(s: HostSignIn): string {
	try {
		return new URL(s.authorize_url ?? '').hostname || s.type;
	} catch {
		return s.type;
	}
}

function signInLine(s: HostSignIn): string {
	switch (s.type) {
		case 'oauth2':
			return m.community_perm_sign_in_oauth({ provider: signInProvider(s) });
		case 'github':
			return m.community_perm_sign_in_github();
		case 'aws':
			return m.community_perm_sign_in_aws();
		case 'gcp':
			return m.community_perm_sign_in_gcp();
		case 'azure':
			return m.community_perm_sign_in_azure();
		default:
			return m.community_perm_sign_in_other({ type: s.type });
	}
}

function networkRule(rule: NetworkRule): string {
	const parts: string[] = [];
	if (rule.any_public_host) parts.push('any_public_host: true');
	if (rule.host) parts.push(`host: ${rule.host}`);
	if (rule.from_config) parts.push(`from_config: ${rule.from_config}`);
	if (rule.port) parts.push(`port: ${rule.port}`);
	if (rule.port_from_config) parts.push(`port_from_config: ${rule.port_from_config}`);
	if (rule.default_port) parts.push(`default_port: ${rule.default_port}`);
	return parts.join(', ');
}

function signInRule(s: HostSignIn): string {
	if (s.type !== 'oauth2') return `type: ${s.type}`;
	const parts = [
		`type: ${s.type}`,
		`authorize_url: ${s.authorize_url ?? ''}`,
		`token_url: ${s.token_url ?? ''}`
	];
	if (s.scopes?.length) parts.push(`scopes: [${s.scopes.join(', ')}]`);
	parts.push(`token_field: ${s.token_field ?? ''}`);
	return parts.join(', ');
}

/** A setting in a plugin's config spec, as far as offersGitHubConnect needs it. */
export interface SpecField {
	name: string;
	hidden?: boolean;
	sensitive?: boolean;
}

/**
 * Whether the pipeline form offers Connect to GitHub in place of a plugin's token setting: for the
 * core github plugin, and for a community plugin whose approved permissions declare the github
 * sign-in. Either way the spec needs the hidden, sensitive connection setting the connection fills.
 */
export function offersGitHubConnect(
	pluginId: string,
	spec: SpecField[],
	approved: Permissions | undefined
): boolean {
	const hasConnection = spec.some(
		(f) => f.name === 'connection' && f.hidden === true && f.sensitive === true
	);
	if (!hasConnection) return false;
	if (pluginId === 'github') return true;
	// Community IDs are namespace/name; a core ID never has a slash
	return pluginId.includes('/') && (approved?.sign_in ?? []).some((s) => s.type === 'github');
}

/** Resource lines: what the plugin expects to need, shown but never needing approval. */
export function resourceLines(r: Resources | undefined): PermissionLine[] {
	const lines: PermissionLine[] = [];
	if (r?.memory)
		lines.push({
			kind: 'resources',
			text: m.community_perm_resources_memory({ memory: r.memory }),
			rule: `memory: ${r.memory}`
		});
	if (r?.processes)
		lines.push({
			kind: 'resources',
			text: m.community_perm_resources_processes({ count: r.processes }),
			rule: `processes: ${r.processes}`
		});
	return lines;
}

/**
 * Says in plain words what a plugin with these permissions may do: network, then files, sign-ins,
 * capabilities and resources. pipeline, when known, names the pipeline a workload identity signs in as.
 */
export function permissionLines(p: Permissions, pipeline?: string): PermissionLine[] {
	const lines: PermissionLine[] = [];
	for (const rule of p.network ?? [])
		lines.push({ kind: 'network', text: networkLine(rule), rule: networkRule(rule) });
	for (const rule of p.files ?? []) {
		const write = rule.access === 'read_write';
		lines.push({
			kind: 'files',
			text: write ? m.community_perm_files_write() : m.community_perm_files_read(),
			rule: `from_config: ${rule.from_config}, access: ${rule.access || 'read'}`
		});
	}
	for (const s of p.sign_in ?? [])
		lines.push({ kind: 'sign_in', text: signInLine(s), rule: signInRule(s) });
	const capabilities = [...(p.capabilities ?? [])].sort((a, b) => {
		const ia = CAPABILITY_ORDER.indexOf(a);
		const ib = CAPABILITY_ORDER.indexOf(b);
		return (
			(ia < 0 ? CAPABILITY_ORDER.length : ia) - (ib < 0 ? CAPABILITY_ORDER.length : ib) ||
			a.localeCompare(b)
		);
	});
	for (const c of capabilities)
		lines.push({ kind: 'capability', text: capabilityLine(c, pipeline), rule: `capability: ${c}` });
	lines.push(...resourceLines(p.resources));
	return lines;
}

/** The lines an update adds: everything that grew, then changed tools and triggers. Resources are left to resourceChange. */
export function growthLines(g: PermissionGrowth | null | undefined): PermissionLine[] {
	if (!g) return [];
	const lines = permissionLines({
		network: g.network,
		files: g.files,
		capabilities: g.capabilities,
		sign_in: g.sign_in
	});
	if (g.tools_changed)
		lines.push({ kind: 'capability', text: m.community_perm_tools_changed(), rule: 'tools' });
	if (g.triggers_changed)
		lines.push({ kind: 'capability', text: m.community_perm_triggers_changed(), rule: 'triggers' });
	return lines;
}

/** Whether an update needs a new approval: anything grew other than the resources the plugin expects to need. */
export function needsReapproval(g: PermissionGrowth | null | undefined): boolean {
	return growthLines(g).length > 0;
}

/** How the resources a plugin expects to need change between two versions, as lines for the new version; empty when they did not change. */
export function resourceChange(
	before: Resources | undefined,
	after: Resources | undefined
): PermissionLine[] {
	const same =
		(before?.memory ?? '') === (after?.memory ?? '') &&
		(before?.processes ?? 0) === (after?.processes ?? 0);
	return same ? [] : resourceLines(after);
}

/** Whether a network rule reaches every host under a domain. */
export function isWildcard(rule: NetworkRule): boolean {
	return !!rule.host?.startsWith('*.');
}
