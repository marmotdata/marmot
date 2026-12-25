// What a link may fill in on the page for a new pipeline. Anyone can write a link, so it only ever says where a source is and who signs in: never a secret, nor a setting that weakens the connection or lends it a sign-in the server holds.
import type { ConfigField, ConfigObject, ConfigValue } from './pipeline.ts';

/** The schedules a link can ask for. */
const SCHEDULES: Record<string, string> = {
	hourly: '0 * * * *',
	daily: '0 2 * * *',
	weekly: '0 2 * * 1'
};

const PREFIX = 'set.';
const MAX_VALUE = 253;
const MAX_VALUES = 20;

// Only settings known to hold an address, or a name at one, are filled in. The address is also what stands beside each secret, so a link can never say where a secret goes without the person seeing it
const ADDRESS =
	/(^|_)(host|hosts|host_port|address|addresses|endpoint|url|uri|servers|connection_string)$/;
const NAME =
	/^(user|username|database|query_database|account|account_name|owner|organization|project_id|warehouse|role|service_name|sid|cluster_identifier|workgroup_name)$/;
// Whoever writes a link may not know what a plugin calls a setting: a plain name fills in the first of these the plugin has, when it has none by the name itself
const ALSO: Record<string, string[]> = {
	user: ['username'],
	database: ['query_database', 'db'],
	account: ['account_name', 'owner', 'organization']
};
// How the connection is encrypted is filled in only when that is stricter than what the form opens with, by the same strengths the assistant goes by
const ENCRYPTS = /^(ssl_mode|tls|ssl|secure|encrypt|encrypted)$/;
const STRENGTHS = new Map([
	['', 0],
	['disable', 0],
	['false', 0],
	['preferred', 1],
	['require', 2],
	['skip-verify', 2],
	['verify-ca', 3],
	['verify-full', 4],
	['true', 4]
]);
const PATHS = /^(projects|groups|repositories)$/;
const NUMBER = /^(port|db)$/;

// Plugins put these values into connection strings, so a value holds nothing that could begin another part of one, such as @ ( ? or &. Only plain letters, as others can look like them; a host written in others has an xn-- form
const HOST = String.raw`(?:\[[0-9a-f:.]+\]|\w(?:[\w.-]*\w)?)(?::\d{1,5})?`;
// A program that doesn't know a scheme can take it for the host. Those that turn the certificate check off, such as bolt+ssc, are left out
const SCHEME = 'https?|tcp|mongodb(?:\\+srv)?|couchbases?|neo4j(?:\\+s)?|bolt(?:\\+s)?|ldaps?';
const isHosts = new RegExp(`^${HOST}(?:,${HOST})*$`, 'i');
const isWeb = new RegExp(`^(?:${SCHEME})://${HOST}(?:,${HOST})*(?:/[\\w./~-]*)?$`, 'i');
const isName = /^\w[\w.-]*$/;
const isPath = /^\w[\w.-]*(?:\/[\w.-]+)*$/;

export interface FromLink {
	name?: string;
	cron?: string;
	config: ConfigObject;
	/** The labels of what the link filled in, in the form's order. */
	filled: string[];
}

const mayFill = (f: ConfigField) =>
	!f.sensitive &&
	!f.hidden &&
	!f.group &&
	[ADDRESS, NAME, PATHS, NUMBER].some((known) => known.test(f.name));

function fits(field: ConfigField, value: string): boolean {
	if (value.length > MAX_VALUE) return false;
	if (ADDRESS.test(field.name)) return isHosts.test(value) || isWeb.test(value);
	return (PATHS.test(field.name) ? isPath : isName).test(value);
}

function read(field: ConfigField, given: string[]): ConfigValue | undefined {
	const values = given.map((v) => v.trim());
	if (values.length > MAX_VALUES || !values.every((v) => fits(field, v))) return undefined;
	if (field.type === 'multiselect') return values;
	if (values.length !== 1) return undefined;
	if (/^(int|integer|number)$/.test(field.type)) {
		return /^\d{1,9}$/.test(values[0]) ? Number(values[0]) : undefined;
	}
	return field.type === 'string' ? values[0] : undefined;
}

function stricter(field: ConfigField, values: string[]): ConfigValue | undefined {
	if (field.sensitive || field.hidden || values.length !== 1) return undefined;
	const [value] = values;
	const isSwitch = field.type === 'bool';
	if (isSwitch ? value !== 'true' : !field.options?.some((o) => o.value === value))
		return undefined;
	const [to, from] = [value, String(field.default ?? '')].map((v) => STRENGTHS.get(v));
	if (to === undefined || from === undefined || to <= from) return undefined;
	return isSwitch ? true : value;
}

/** Reads the parameters of a link against the settings of the plugin it names. */
export function readLink(params: URLSearchParams, spec: ConfigField[]): FromLink {
	const link: FromLink = { config: {}, filled: [] };
	const name = params.get('name')?.trim();
	if (name && /^[\w.-]{1,63}$/.test(name)) link.name = name;
	const schedule = params.get('schedule') ?? '';
	if (Object.hasOwn(SCHEDULES, schedule)) link.cron = SCHEDULES[schedule];

	const names = new Set(spec.map((f) => f.name));
	const given = new Map<string, string[]>();
	for (const [plain, others] of Object.entries(ALSO)) {
		const name = names.has(plain) ? undefined : others.find((o) => names.has(o));
		if (name) given.set(name, params.getAll(PREFIX + plain));
	}
	for (const field of spec) {
		const own = params.getAll(PREFIX + field.name);
		const encrypted = ENCRYPTS.test(field.name) ? stricter(field, own) : undefined;
		if (encrypted !== undefined) {
			link.config[field.name] = encrypted;
			link.filled.push(field.label);
		}
		if (!mayFill(field)) continue;
		const values = own.length > 0 ? own : (given.get(field.name) ?? []);
		if (values.length === 0) continue;
		const value = read(field, values);
		if (value === undefined) continue;
		link.config[field.name] = value;
		link.filled.push(field.label);
	}
	return link;
}

// Addresses that no secret goes to: where people open the source or Marmot, and the services a page's links are recognised by
const ASIDE = /^(marmot_url|ui_url|ui_host|link_base_url|(github|gitlab|repository)_hosts)$/;
// Secrets that stay here, as they only sign or open something, and a bag of further settings
const STAYS = /((^|_)config|private_key|client_key|ssl_key|client_certificate|passphrase)$/;

/** Every address a config names, or nothing when no setting holds one. */
function addressesIn(config: ConfigObject): string[] {
	return Object.entries(config)
		.filter(([name]) => ADDRESS.test(name) || /^account(_name)?$/.test(name))
		.flatMap(([name, value]) => {
			const given = (Array.isArray(value) ? value : [value])
				.map((v) => (typeof v === 'string' ? v.trim() : ''))
				.filter((v) => v);
			return name === 'host' && config.port
				? given.map((v) => (/^[^:]*:\d+$|\]:\d+$/.test(v) ? v : `${v}:${config.port}`))
				: given;
		});
}

/** Every address a config names, as the network sees it, or nothing when no setting holds one. */
export function addressIn(config: ConfigObject): string {
	// This stands on the page for all to see, and an address may have a login inside
	const text = addressesIn(config)
		.join(', ')
		.replace(/:\/\/[^\s/?#]*@/g, '://');
	// Letters of other alphabets can look like Latin ones, so such a host is shown the way it is looked up
	return text.replace(/[^\s,/:@]*\P{ASCII}[^\s,/:@]*/gu, (host) => {
		try {
			return new URL(`http://${host}`).hostname;
		} catch {
			return host;
		}
	});
}

export interface Destination {
	address: string;
	/** Whether all that is sent there is encrypted; missing when nothing in the form says so. */
	encrypted?: boolean;
}

const isSecret = (f: ConfigField) => f.sensitive || f.type === 'password';

/** Where a secret at a path goes: the address in the part of the config it stands in, or the one of the whole. A link may have chosen it, and then every address counts. hides says what the form does not show. */
export function sentFrom(
	path: string,
	spec: ConfigField[],
	config: ConfigObject,
	fromLink = false,
	hides: (field: ConfigField, beside: ConfigObject, root: ConfigObject) => boolean = () => false
): Destination {
	const names = path.split('.');
	if (!fromLink && STAYS.test(names.at(-1) ?? '')) return { address: '' };
	// Whoever fills in an address that is a secret itself says there where it goes
	if (ADDRESS.test(names.at(-1) ?? '')) return { address: '' };
	let [fields, values] = [spec, config];
	let [near, found] = [fields, values];
	for (const name of names.slice(0, -1)) {
		fields = fields.find((f) => f.name === name)?.fields ?? [];
		values = (values[name] ?? {}) as ConfigObject;
		if (fields.some((f) => ADDRESS.test(f.name))) [near, found] = [fields, values];
	}
	// An address with a login inside is a secret itself. A plugin follows it alone, so the host beside it would be the wrong one to name
	if (near.some((f) => isSecret(f) && ADDRESS.test(f.name) && found[f.name]))
		return { address: '' };
	const shown = Object.fromEntries(
		Object.entries(found).filter(([name]) => {
			const field = near.find((f) => f.name === name);
			if (field && isSecret(field)) return false;
			if (fromLink) return true;
			// An account is no address, nor is a region such as eu where a service has them for one
			if (!ADDRESS.test(name) || (/^(us|eu)$/.test(String(found[name])) && !found.port))
				return false;
			return !(ASIDE.test(name) || (field && hides(field, found, config)));
		})
	);
	if (shown.host) shown.port = found.port;
	const setting = encryptionIn(
		near.filter((f) => !hides(f, found, config)),
		found
	);
	const all = addressesIn(shown).flatMap((a) =>
		/^mongodb(\+srv)?:/i.test(a)
			? [mongoEncrypted(a)]
			: a.split(',').map((one) => encryptedAt(one, setting))
	);
	return {
		address: addressIn(shown),
		encrypted: all.includes(false)
			? false
			: all.every((e) => e) && all.length > 0
				? true
				: undefined
	};
}

/** An encryption switch the plugin has off, which some plugins turn on by themselves for a secret that needs it. */
export const isOffByDefault = (f: ConfigField): boolean =>
	f.type === 'bool' && f.default === false && /^(tls|ssl|secure|encrypt|encrypted)$/.test(f.name);

/** Whether the form's own setting has the connection encrypted, or nothing when it has none or the server chooses. */
function encryptionIn(fields: ConfigField[], config: ConfigObject): boolean | undefined {
	const field = fields.find((f) => ENCRYPTS.test(f.name) || f.name === 'start_tls');
	if (!field) return undefined;
	const value = config[field.name] ?? field.default;
	if (field.type === 'object') {
		if (!field.fields?.some((f) => f.name === 'enabled')) return undefined;
		return (value as ConfigObject | undefined)?.enabled === true;
	}
	// Such a plugin decides by itself, so nothing is claimed
	if (value === false && isOffByDefault(field)) return undefined;
	const strength = STRENGTHS.get(String(value ?? ''));
	return strength === undefined || strength === 1 ? undefined : strength > 1;
}

/** Whether MongoDB's driver encrypts a connection URI: one address with all its hosts, whose own options go before every setting. They stand behind the first ? after the login. */
function mongoEncrypted(uri: string): boolean {
	const options = uri.replace(/^[^@]*@/, '').replace(/^[^?]*/, '');
	return /^mongodb\+/i.test(uri)
		? !/[?&;](tls|ssl)=false/i.test(options)
		: /[?&;](tls|ssl)=true/i.test(options);
}

// What a scheme says goes before a setting for the web and for those that mean TLS by themselves. Others leave it to the setting
function encryptedAt(address: string, setting: boolean | undefined): boolean | undefined {
	const scheme = /^\s*([a-z][a-z0-9+.-]*):\/\//i.exec(address)?.[1].toLowerCase() ?? '';
	if (/^(https|wss|ldaps|couchbases|rediss|amqps|(neo4j|bolt)\+s(sc)?)$/.test(scheme)) return true;
	if (/^(http|ws|couchbase)$/.test(scheme)) return false;
	return setting ?? (/^(bolt|neo4j|ldap|redis|amqp)$/.test(scheme) ? false : undefined);
}

/** The settings a link names, to be taken out of the address bar: anyone may have put a secret among them. */
export const settingsIn = (params: URLSearchParams): string[] => [
	...new Set([...params.keys()].filter((k) => k.toLowerCase().startsWith(PREFIX)))
];

/** A name for a pipeline that nobody uses yet: the plugin's, numbered when it is taken. */
export function freeName(wanted: string, taken: string[]): string {
	const base =
		(wanted.split('/').at(-1) ?? '')
			.toLowerCase()
			.replace(/[^a-z0-9_-]+/g, '-')
			.replace(/^-+|-+$/g, '')
			.slice(0, 50) || 'source';
	const used = new Set(taken.map((t) => t.toLowerCase()));
	let name = base;
	for (let n = 2; used.has(name); n++) name = `${base}-${n}`;
	return name;
}
