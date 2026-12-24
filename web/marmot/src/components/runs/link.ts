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
// A setting that is no secret itself may still point at one, such as a token file on the server
const NEVER =
	/(^|_)(file|path|key|keys|cert|certificate|ca|fingerprint|token|secret|password|credentials?|role_arn|proxy)(_|$)/;

export interface FromLink {
	name?: string;
	cron?: string;
	config: ConfigObject;
	/** The labels of what the link filled in, in the form's order. */
	filled: string[];
	/** Names in the link that were not used, to be taken out of the address bar. */
	refused: string[];
}

const mayFill = (f: ConfigField) =>
	!f.sensitive &&
	!f.hidden &&
	!f.group &&
	f.name !== 'tags' &&
	/^(string|int|integer|number|select|multiselect)$/.test(f.type) &&
	!NEVER.test(f.name);

/** Whether a value is plain text on one line that holds no login, as an address with one would. */
const isPlain = (v: string) =>
	v !== '' && v.length <= MAX_VALUE && !/[\p{C}\p{Zl}\p{Zp}]/u.test(v) && !/:\/\/[^/]*@/.test(v);

function read(field: ConfigField, given: string[]): ConfigValue | undefined {
	const values = given.map((v) => v.trim());
	if (values.length > MAX_VALUES || !values.every(isPlain)) return undefined;
	if (field.type === 'multiselect') return values;
	if (values.length !== 1) return undefined;
	const [value] = values;
	if (field.options?.length)
		return field.options.some((o) => o.value === value) ? value : undefined;
	if (/^(int|integer|number)$/.test(field.type)) {
		return /^\d{1,9}$/.test(value) ? Number(value) : undefined;
	}
	return value;
}

/** Reads the parameters of a link against the settings of the plugin it names. */
export function readLink(params: URLSearchParams, spec: ConfigField[]): FromLink {
	const link: FromLink = { config: {}, filled: [], refused: [] };
	const name = params.get('name')?.trim();
	if (name && /^[\w.-]{1,63}$/.test(name)) link.name = name;
	const schedule = params.get('schedule') ?? '';
	if (Object.hasOwn(SCHEDULES, schedule)) link.cron = SCHEDULES[schedule];

	const names = new Set([...params.keys()].filter((k) => k.startsWith(PREFIX)));
	for (const field of spec) {
		const key = PREFIX + field.name;
		if (!names.has(key) || !mayFill(field)) continue;
		const value = read(field, params.getAll(key));
		if (value === undefined) continue;
		names.delete(key);
		link.config[field.name] = value;
		link.filled.push(field.label);
	}
	link.refused = [...names];
	return link;
}

/** The whole address a config connects to, as the network sees it, or nothing when no setting holds one. */
export function addressIn(config: ConfigObject): string {
	const of = (name: string) => {
		const v = config[name];
		return Array.isArray(v) ? v.join(', ') : v === undefined || v === null ? '' : String(v);
	};
	const name = [
		'host',
		'url',
		'uri',
		'instance_url',
		'addresses',
		'hosts',
		'bootstrap_servers',
		'connection_string',
		'account',
		'account_name'
	].find((n) => of(n));
	if (!name) return '';
	// Letters of other alphabets can look like Latin ones, so such a host is shown the way it is looked up
	const text = of(name).replace(/[^\s,/:@]*\P{ASCII}[^\s,/:@]*/gu, (host) => {
		try {
			return new URL(`http://${host}`).hostname;
		} catch {
			return host;
		}
	});
	const port = of('port');
	return name === 'host' && port ? `${text}:${port}` : text;
}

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
