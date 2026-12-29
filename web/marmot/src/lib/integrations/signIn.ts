import { fetchApi } from '#lib/api.ts';
import {
	conditionHolds,
	type ConfigField,
	type ConfigObject,
	type ConfigValue
} from '#components/runs/pipeline.ts';

// The ways a plugin can sign in to its source, and what the form for a source shows, clears and asks for with each. Settings are named by path, such as credentials.role_arn.

/** One way to sign in, as a plugin declares it. */
export interface SignInMethod {
	id: string;
	/** Missing for a sign-in with an identity, which the form names itself. */
	label?: string;
	description?: string;
	fields?: string[];
	required?: string[];
	/** Set when it signs in with an identity of the server instead of a secret: marmot or kubernetes. */
	identity?: string;
	federation?: {
		kind: string;
		cloud?: string;
		/** What to set up in the source so that it trusts Marmot. */
		trust?: TrustStep[];
	};
	/** The plugin's order for the way to start with, 1 first. */
	recommended?: number;
}

/** One step to have a source trust Marmot. Its texts hold placeholders such as {{issuer}}. */
export interface TrustStep {
	title: string;
	text?: string;
	code?: string;
	language?: string;
	filename?: string;
}

/** What a source has to trust for one pipeline. */
export interface PipelineIdentity {
	issuer: string;
	jwks_uri: string;
	/** Empty for a pipeline that is not saved yet on a server that names pipelines by id. */
	subject: string;
	audience?: string;
}

export const MARMOT = 'marmot';
export const KUBERNETES = 'kubernetes';
/** The way that stands for the credentials a plugin takes but declares no way for. */
export const OTHER = '@other';
/** The way of a saved source that fits none, which shows every setting. */
export const AS_SAVED = '@saved';

const AUDIENCE = 'audience';
const CONNECTION = 'connection';

// Credentials that plugins take beside the ways they declare
const CREDENTIALS = [
	'credentials_json',
	'credentials_file',
	'credentials_path',
	'use_default_credentials',
	'disable_auth',
	'connection_string',
	'account_key',
	'access_token',
	CONNECTION,
	'credentials.use_default',
	'credentials.id',
	'credentials.secret',
	'credentials.token',
	'credentials.profile',
	'credentials.credentials_json',
	'credentials.credentials_file'
];

let identities: Promise<string[]> | null = null;

/** The identities this server can sign in to sources with. Without an answer there are none, and the next call asks again. */
export function serverIdentities(): Promise<string[]> {
	identities ??= fetchApi('/host-identities')
		.then(async (res) => {
			if (!res.ok) throw new Error(String(res.status));
			const body = (await res.json()) as { identities?: { name: string }[] };
			return (body.identities ?? []).map((i) => i.name);
		})
		.catch(() => {
			identities = null;
			return [];
		});
	return identities;
}

/** What a source has to trust for a pipeline with these settings, or null when the server cannot say. */
export async function previewIdentity(
	pluginId: string,
	config: ConfigObject,
	name: string,
	scheduleId?: string
): Promise<PipelineIdentity | null> {
	try {
		const res = await fetchApi('/ingestion/identity', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ plugin_id: pluginId, config, name, schedule_id: scheduleId })
		});
		return res.ok ? ((await res.json()) as PipelineIdentity) : null;
	} catch {
		return null;
	}
}

const isObject = (value: unknown): value is ConfigObject =>
	!!value && typeof value === 'object' && !Array.isArray(value);

function fieldAt(spec: ConfigField[], path: string): ConfigField | undefined {
	let fields: ConfigField[] = spec;
	let field: ConfigField | undefined;
	for (const name of path.split('.')) {
		field = fields.find((f) => f.name === name);
		fields = field?.fields ?? [];
	}
	return field;
}

export function valueAt(config: ConfigObject, path: string): ConfigValue {
	return path
		.split('.')
		.reduce<ConfigValue>((at, name) => (isObject(at) ? at[name] : undefined), config);
}

function put(config: ConfigObject, path: string, value: ConfigValue) {
	const names = path.split('.');
	const last = names.pop() ?? path;
	let holder = config;
	for (const name of names) {
		if (!isObject(holder[name])) holder[name] = {};
		holder = holder[name] as ConfigObject;
	}
	if (value === undefined) delete holder[last];
	else holder[last] = value;
}

const isSet = (value: ConfigValue): boolean => {
	if (typeof value === 'string') return value.trim() !== '';
	if (Array.isArray(value)) return value.length > 0;
	if (isObject(value)) return Object.values(value).some(isSet);
	return value !== undefined && value !== null && value !== false;
};

// A region says where a service is, whichever way signs in there
const isRegion = (path: string) => /(^|\.)region$/.test(path);

/** Everything the form needs to know of a plugin's ways to sign in. */
export interface Ways {
	/** Marmot's identity first, then the others in the plugin's order. */
	all: SignInMethod[];
	/** Every setting that belongs to some way. What the chosen way does not use is hidden and cleared. */
	settings: string[];
}

export function waysToSignIn(
	declared: SignInMethod[] | null | undefined,
	spec: ConfigField[]
): Ways {
	const methods = (declared ?? []).map((method) => {
		const fields = [...new Set([...(method.fields ?? []), ...(method.required ?? [])])];
		if (method.identity === MARMOT) fields.push(AUDIENCE);
		// Connecting by a click stands in for the token
		if (fields.includes('token') && fieldAt(spec, CONNECTION)?.hidden) fields.push(CONNECTION);
		return { ...method, fields };
	});
	const isMarmot = (method: SignInMethod) => method.identity === MARMOT;
	const all: SignInMethod[] = [
		...methods.filter(isMarmot),
		...methods.filter((method) => !isMarmot(method))
	];
	const named = new Set(methods.flatMap((method) => method.fields));
	const rest = CREDENTIALS.filter((path) => fieldAt(spec, path) && !named.has(path));
	const settings = [...new Set([...named, ...rest])];
	if (
		methods.some(isMarmot) &&
		(rest.some((path) => !fieldAt(spec, path)?.hidden) || methods.every(isMarmot))
	)
		all.push({ id: OTHER, fields: [...rest, ...[...named].filter(isRegion)] });
	return { all, settings };
}

/** Whether this server can sign in that way. */
export const canUse = (method: SignInMethod, held: string[]) =>
	!method.identity || held.includes(method.identity);

/** Whether the other settings leave room for a way, as a role on AWS has none in a catalog that is not on AWS. */
export function applies(method: SignInMethod, spec: ConfigField[], config: ConfigObject): boolean {
	const own = new Set((method.fields ?? []).map((path) => path.split('.')[0]));
	const hidden = (path: string) => {
		const condition = spec.find((f) => f.name === path.split('.')[0])?.show_when;
		if (!condition || condition.field === CONNECTION || own.has(condition.field)) return false;
		return !conditionHolds(condition, config);
	};
	if (method.required?.length) return !method.required.some(hidden);
	const shown = (method.fields ?? []).filter((path) => path !== AUDIENCE);
	return shown.length === 0 || !shown.every(hidden);
}

/** The ways to offer, the one a new source starts with first. One that needs an identity the server lacks is left out, unless the source uses it. */
export function offeredWays(
	ways: Ways,
	spec: ConfigField[],
	config: ConfigObject,
	held: string[],
	current = ''
): SignInMethod[] {
	const offered = ways.all.filter(
		(method) => (canUse(method, held) || method.id === current) && applies(method, spec, config)
	);
	const withMarmot = offered.some((method) => method.identity === MARMOT);
	const known = offered.filter((method) => method.id !== OTHER || withMarmot);
	const start = firstWay(known);
	const shown = [...known.filter((m) => m === start), ...known.filter((m) => m !== start)];
	if (current === AS_SAVED && shown.length > 1)
		shown.push({ id: AS_SAVED, fields: ways.settings.filter((path) => path !== AUDIENCE) });
	return shown;
}

/** Whether a setting that some way signs in with was chosen. */
export const anySet = (ways: Ways, spec: ConfigField[], config: ConfigObject): boolean =>
	isSet(config[AUDIENCE]) || ways.settings.some((path) => isChosen(spec, config, path));

function isChosen(spec: ConfigField[], config: ConfigObject, path: string): boolean {
	const value = valueAt(config, path);
	return path !== AUDIENCE && !isRegion(path) && isSet(value) && value !== defaultAt(spec, path);
}

/** The way a config signs in, as the server reads it. A saved one that also holds what belongs to other ways fits none, as nobody can tell which of them was meant. */
export function wayInUse(
	ways: SignInMethod[],
	spec: ConfigField[],
	config: ConfigObject,
	held: string[],
	saved: boolean
): SignInMethod | undefined {
	const federated = isSet(config[AUDIENCE]);
	const pool = ways.filter((method) =>
		federated
			? method.identity === MARMOT
			: // The settings of a cloud turn on Marmot's identity by themselves; elsewhere only the audience does
				method.identity !== MARMOT || method.federation?.kind === 'cloud-sts'
	);
	const chosen = (path: string) => isChosen(spec, config, path);
	const owners = (path: string) => ways.filter((method) => method.fields?.includes(path)).length;
	const uses = (method: SignInMethod, test: (path: string) => boolean) =>
		(method.fields ?? []).some(test);
	const used =
		pool.find((method) => uses(method, (path) => owners(path) === 1 && chosen(path))) ??
		pool.find(
			(method) =>
				method.required?.length && method.required.every((path) => isSet(valueAt(config, path)))
		) ??
		pool.find((method) => uses(method, chosen)) ??
		(federated ? pool[0] : undefined);
	if (!saved) return used;
	const others = ways.flatMap((method) => method.fields ?? []);
	if (used && others.some((path) => !used.fields?.includes(path) && chosen(path))) return undefined;
	return (
		used ??
		// With nothing set it signs in the way that needs nothing
		pool.find(
			(method) =>
				method.identity !== MARMOT &&
				method.id !== OTHER &&
				canUse(method, held) &&
				!method.required?.length
		) ??
		pool.find((method) => method.id === OTHER)
	);
}

const defaultAt = (spec: ConfigField[], path: string) => fieldAt(spec, path)?.default;

/** The way a new source starts with. Marmot's identity comes before a secret, but not where it is tied to one cloud, which most databases are not in, nor where the plugin names no other way. */
export function firstWay(offered: SignInMethod[]): SignInMethod | undefined {
	const ranked = offered
		.filter((method) => method.recommended)
		.sort((a, b) => (a.recommended ?? 0) - (b.recommended ?? 0));
	const declared = offered.filter((method) => method.id !== OTHER);
	const marmot = declared.find((method) => method.identity === MARMOT && !method.label);
	return (
		ranked[0] ??
		(declared.some((method) => method.identity !== MARMOT) ? marmot : undefined) ??
		offered.find((method) => method.identity !== MARMOT) ??
		offered[0]
	);
}

/** Whether the ways beside the first are all Marmot's identity. The form then stays the one people know, with those folded below it. */
export const foldsOthers = (offered: SignInMethod[]): boolean =>
	offered.length > 1 &&
	offered[0].identity !== MARMOT &&
	offered.slice(1).every((method) => method.identity === MARMOT || method.id === AS_SAVED);

/** Switches a config to a way: what only other ways use is taken out, so a source never keeps a secret of a way it does not use. What is taken out goes into put aside, for whoever switches back before saving. Returns the settings that changed. */
export function switchTo(
	method: SignInMethod,
	ways: Ways,
	config: ConfigObject,
	aside: Map<string, ConfigValue>
): string[] {
	const own = new Set(method.fields ?? []);
	const changed: string[] = [];
	for (const path of ways.settings) {
		const value = valueAt(config, path);
		if (!own.has(path)) {
			// Nothing to take out, though off says something where on is the default
			if (!isSet(value) && value !== false) continue;
			if (isSet(value) || !aside.has(path)) aside.set(path, value);
			put(config, path, isObject(value) ? {} : undefined);
			changed.push(path);
		} else if (!isSet(value) && aside.has(path)) {
			put(config, path, aside.get(path));
			aside.delete(path);
			changed.push(path);
		}
	}
	// The server works out the real audience from the other settings
	if (method.identity === MARMOT && !isSet(config[AUDIENCE])) {
		config[AUDIENCE] = MARMOT;
		if (!changed.includes(AUDIENCE)) changed.push(AUDIENCE);
	}
	return changed;
}

/** The first setting a way needs that is still empty. */
export const missingFor = (method: SignInMethod, config: ConfigObject): string | undefined =>
	method.required?.find(
		(path) =>
			!isSet(valueAt(config, path)) && !(path === 'token' && isSet(valueAt(config, CONNECTION)))
	);

const inJSON = (value: string) => JSON.stringify(value).slice(1, -1);
// In an ini file a mark of a comment ends a value and $ and % begin a variable, quoted or not, but JSON can spell them otherwise
const inINI = (value: string) =>
	inJSON(value).replace(/[#;$%`]/g, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`);

/** Whether text ends inside single or double quotes, and which. */
function quoteAt(text: string, quotes: string): string {
	let open = '';
	for (let i = 0; i < text.length; i++) {
		if (text[i] === '\\' && open !== "'") i++;
		else if (open ? text[i] === open : quotes.includes(text[i])) open = open ? '' : text[i];
	}
	return open;
}

/** A value as it has to stand in a block of code after what comes before it there, so that nothing in it ends a string or a command. */
function escaped(value: string, before: string, language: string | undefined): string {
	switch (language) {
		case 'json':
			return inJSON(value);
		case 'ini':
			return quoteAt(before, '"') ? inINI(value) : value;
		case 'yaml':
			return quoteAt(before, '"')
				? inJSON(value)
				: /^[\w./:@+=-]*[\w/]$/.test(value)
					? value
					: JSON.stringify(value);
		case 'sql': {
			const quote = quoteAt(before, `'"`);
			if (quote) return value.replaceAll(quote, quote + quote);
			return /^[a-z_][a-z0-9_]*$/.test(value) ? value : `"${value.replaceAll('"', '""')}"`;
		}
		case 'sh': {
			const quote = quoteAt(before, `'"`);
			if (quote === '"') return value.replace(/["\\$`]/g, '\\$&');
			if (!quote) return /^[\w./:@%+=,-]+$/.test(value) ? value : `'${closes(value)}'`;
			// A JSON document stands in the quotes
			const json = quoteAt(before.slice(before.lastIndexOf("'") + 1), '"');
			return closes(json ? inJSON(value) : value);
		}
		default:
			return value;
	}
}

// A single quote in a shell's single quotes ends them, stands by itself and begins them again
const closes = (value: string) => value.replaceAll("'", `'\\''`);

/** A trust step's text with its placeholders filled in, for a block of code as its language needs them. What is not known yet stays to be seen, in angle brackets. */
export function fillTrust(
	text: string,
	identity: PipelineIdentity | null,
	config: ConfigObject,
	language?: string
): string {
	const values: Record<string, ConfigValue> = {
		issuer: identity?.issuer,
		issuer_host: identity?.issuer.replace(/^https?:\/\//, ''),
		jwks_uri: identity?.jwks_uri,
		subject: identity?.subject,
		audience: identity?.audience
	};
	return text.replace(/\{\{\s*([^}]*?)\s*\}\}/g, (_, name: string, at: number) => {
		const value = name.startsWith('config.')
			? valueAt(config, name.slice('config.'.length))
			: values[name];
		if (typeof value === 'string' && value.trim())
			return escaped(value.trim(), text.slice(0, at), language);
		return `<${(name.split('.').at(-1) ?? name).replace(/_/g, '-')}>`;
	});
}
