import { regularCron } from '#lib/utils/cron.ts';
import { isOffByDefault } from './link.ts';
import cronstrue from 'cronstrue/i18n';
import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { fetchApi } from '#lib/api.ts';
import type { PipelineIdentity, SignInMethod } from '#lib/integrations/signIn.ts';
import type { Run as StripRun } from '@marmotdata/elements/classes/run-strip.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';

// Shapes and helpers shared by the Plugins list, the pipeline page and the pipeline create and edit forms

export type ConfigValue =
	string | number | boolean | null | undefined | ConfigValue[] | { [key: string]: ConfigValue };

export type ConfigObject = Record<string, ConfigValue>;

export interface ConfigField {
	name: string;
	type: string;
	label: string;
	description: string;
	required: boolean;
	default?: unknown;
	options?: { label: string; value: string }[];
	sensitive: boolean;
	placeholder?: string;
	fields?: ConfigField[];
	is_array?: boolean;
	// The plugin names the section a field belongs to; ungrouped fields are the connection essentials
	group?: string;
	validation?: { pattern?: string; min?: number; max?: number };
	/** When the field shows: while another equals value, or as operator says. */
	show_when?: { field: string; value: string; operator?: string };
	hidden?: boolean;
}

export interface PluginInfo {
	id: string;
	name: string;
	description?: string;
	icon?: string;
	category?: string;
	config_spec?: ConfigField[];
	supports_query?: boolean;
	/** Whether Marmot can count what the tables of its sources hold. */
	checks_tables?: boolean;
	features?: string[];
	// The kinds of asset the plugin documents and whether it finds lineage, read from its metadata
	catalogs?: string[];
	produces_lineage?: boolean;
	/** What the plugin can do in its source beyond reading the catalog. */
	tools?: { name: string; title: string; reversibility: string }[];
	/** The ways to sign in that the plugin declares. */
	sign_in?: SignInMethod[];
	// Installed plugins carry their settings; an available one is installed when picked, and an unavailable one can't be installed on this server, for the reason in error
	state?: 'installed' | 'available' | 'unavailable';
	origin?: 'core' | 'index' | 'local' | 'community';
	error?: string;
}

/** Whether a plugin from the list is installed; entries from servers that predate install states always are. */
export function isInstalled(p: Pick<PluginInfo, 'state'>): boolean {
	return (p.state ?? 'installed') === 'installed';
}

// What a connection test learned: the plugin connected and finished, timed out or failed with an error
export interface ConnectionTestResult {
	succeeded: boolean;
	timed_out?: boolean;
	error?: string;
	duration_ms: number;
	assets: number;
	tables: number;
	lineage: number;
	asset_types?: Record<string, number>;
	/** What to settle before relying on settings that work, as sentences. */
	warnings?: string[];
	/** The certificate the test stopped at, which nobody vouches for. */
	certificate?: UntrustedCertificate;
	/** The one setting that would let the connection go on with less protection. */
	less_safe?: LessSafeSetting;
	/** The settings sign in with Marmot's identity and the source does not trust the pipeline. */
	identity_refused?: boolean;
}

export interface LessSafeSetting {
	reason: 'plaintext' | 'certificate';
	setting: string;
	value: string | boolean;
}

export interface UntrustedCertificate {
	fingerprint: string;
	/** The plugin's words for the server and for where its fingerprint is shown; either may be missing. */
	product?: string;
	where?: string;
	/** Another certificate was trusted before, so this one is never offered in one step. */
	changed: boolean;
	/** It counts as changed because the pipeline ran well before without trusting any certificate. */
	ran_before?: boolean;
	trusted_fingerprint?: string;
	trusted_by?: string;
	trusted_at?: string;
}

/** The setting every plugin keeps the fingerprint of a trusted certificate in. */
export const CERTIFICATE_FIELD = 'certificate_fingerprint';

/** The setting that would trust a certificate, when the form shows it: a value in a setting that is not sent would trust nothing. */
export function certificateField(
	spec: ConfigField[] | null | undefined,
	config: ConfigObject
): ConfigField | undefined {
	return spec?.find(
		(f) => f.name === CERTIFICATE_FIELD && !f.hidden && !shouldHideField(f, config)
	);
}

// What plugins call the details of the things they list. Whatever a list itself is stays, as a plugin may sign in for nothing else
const DETAILS =
	/^(include|discover|enable)_(.+_)?(columns|foreign_keys|lineage|metrics|statistics|row_counts|run_history|content|indexes|index_stats|partitions|partition_info)$/;

/** A config for a look at the connection alone, without the details of what the source holds, which take long to read from a large one. */
export function withoutDetails(
	spec: ConfigField[] | null | undefined,
	config: ConfigObject
): ConfigObject {
	const details = (spec ?? []).filter((f) => f.type === 'bool' && DETAILS.test(f.name));
	return { ...config, ...Object.fromEntries(details.map((f) => [f.name, false])) };
}

// What the drivers of databases say, and services over HTTP. No answer and a refused connection are no sign of it.
const LOGIN_REFUSED =
	/authentication ?failed|access denied for user .*using password|login failed for user|\berror 1698\b|\bORA-01017\b|authorization violation|\b(?:WRONGPASS|NOAUTH)\b|\b401 unauthorized\b|\bstatus(?: code)?:? 401\b/i;

// Whatever a source answers is searched for it, and a source may answer anything at any length
const MAX_SEARCHED = 2000;

/** Whether a failed test says for certain that the source turned the login down. */
export const refusedLogin = (result: ConnectionTestResult | undefined): boolean =>
	!!result &&
	!result.succeeded &&
	!result.timed_out &&
	LOGIN_REFUSED.test((result.error ?? '').slice(0, MAX_SEARCHED));

/** Remembers which certificate was trusted during a visit to the form, so that neither emptying the setting nor editing another makes a changed one a first one before anything is saved. */
export class TrustedHere {
	#byPlugin = new Map<string, string>();

	/** Remembers a certificate as trusted, whatever the test that follows says. */
	trust(fingerprint: string, pluginId: string) {
		this.#byPlugin.set(pluginId, asFingerprint(fingerprint));
	}

	/** The result of testing config as the form shows it. */
	show(
		result: ConnectionTestResult | undefined,
		config: ConfigObject,
		pluginId: string
	): ConnectionTestResult | null {
		if (!result) return null;
		const tested = config[CERTIFICATE_FIELD];
		if (tested && typeof tested === 'string' && (result.succeeded || result.certificate)) {
			this.trust(tested, pluginId);
		}
		const certificate = result.certificate;
		const trusted = this.#byPlugin.get(pluginId);
		if (!certificate || certificate.changed || !trusted || trusted === certificate.fingerprint) {
			return result;
		}
		return {
			...result,
			certificate: { ...certificate, changed: true, trusted_fingerprint: trusted }
		};
	}
}

/** A fingerprint as Marmot writes it, however it was typed. */
function asFingerprint(text: string): string {
	const hex = text.slice(text.lastIndexOf('=') + 1).replace(/[^0-9a-f]/gi, '');
	return (hex.toUpperCase().match(/../g) ?? []).join(':');
}

export interface ConnectionTestResponse {
	valid: boolean;
	errors?: { field: string; message: string }[];
	result?: ConnectionTestResult;
}

export interface Pipeline {
	id: string;
	mrn: string;
	name: string;
	plugin_id: string;
	config: ConfigObject;
	cron_expression: string;
	enabled: boolean;
	queryable?: boolean;
	ingest_on_query?: boolean;
	/** Whether Marmot counts in its tables while it answers queries. Absent for a plugin it cannot count for. */
	check_tables?: boolean;
	last_run_at?: string;
	last_run_status?: string;
	next_run_at?: string;
	managed_by?: string;
	/** Set when a plugin running outside Marmot serves this source's queries. */
	served_by_id?: string;
	/** Whether that plugin holds a live connection now. */
	serving_connected?: boolean;
	description?: string;
	owner_type?: 'user' | 'team';
	owner_id?: string;
	owner_name?: string;
	asset_count?: number;
	created_by?: string;
	/** The creator's display name, empty once that user is deleted. */
	created_by_name?: string;
	created_at: string;
	updated_at: string;
	/** What a source has to trust, on a server with an issuer. It has an audience when the settings sign in with Marmot's identity. */
	identity?: PipelineIdentity;
	/** The self-made certificate the pipeline was last told to trust; in_use is false once its settings no longer name it. */
	certificate?: {
		fingerprint: string;
		in_use: boolean;
		/** Both missing when an older release wrote the setting. */
		trusted_by?: string;
		trusted_at?: string;
	};
}

export type RunStatus = 'pending' | 'claimed' | 'running' | 'succeeded' | 'failed' | 'cancelled';

/** What a run kept because it found nothing where there was something. */
export interface MissingAssets {
	count: number;
	types: { type: string; count: number }[];
	/** The types it found nothing of, and the first of the containers it found empty. */
	none_of?: { type: string; count: number }[];
	inside?: { name: string }[];
	inside_count?: number;
	/** It found no asset at all, and others counts the links, documents and terms kept then. */
	nothing?: boolean;
	others?: number;
	/** What the plugin said of why it found none of a type. */
	reasons?: string[];
	/** Those of the run's warnings that tell this. */
	warnings?: string[];
	removing?: boolean;
	removed?: number;
	still_described?: number;
	removed_by?: string;
	removed_at?: string;
}

export interface JobRun {
	id: string;
	schedule_id?: string;
	plugin_run_id?: string;
	pipeline_name: string;
	source_name: string;
	run_id: string;
	status: RunStatus;
	claimed_by?: string;
	claimed_at?: string;
	started_at?: string;
	connecting_at?: string;
	extracting_at?: string;
	writing_at?: string;
	finished_at?: string;
	log?: string;
	error_message?: string;
	/** What to know of a run that succeeded, such as a part of the source it could not read */
	warnings?: string[];
	/** The first of the warnings says that the run found nothing. */
	found_nothing?: boolean;
	missing?: MissingAssets;
	/** The run stopped because the source showed a certificate that is not trusted. */
	certificate_not_trusted?: boolean;
	/** The run signed in with Marmot's identity and the source does not trust the pipeline. */
	identity_refused?: boolean;
	assets_created: number;
	assets_updated: number;
	assets_deleted: number;
	lineage_created?: number;
	documentation_added?: number;
	config?: ConfigObject;
	created_by: string;
	created_at: string;
	updated_at?: string;
}

// The base fields every plugin shares; the forms give them their own step
export const BASE_FIELDS = new Set(['tags', 'external_links', 'filter']);

// Plugin groups in the order the forms show them; any other group follows in the order the plugin uses it
export const CLOUD_SIGN_IN = 'Cloud sign-in';
export const GROUP_ORDER = [
	'Authentication',
	CLOUD_SIGN_IN,
	'Discovery',
	'Advanced',
	'AI enrichment'
];

const CLOUDS = new Set(['aws', 'gcp', 'azure']);

// Groups that most people leave alone, so they start folded. A tool runs once it is switched on in Marmot, or in the policy file of a runner of your own
export const FOLDED_GROUPS = new Set([CLOUD_SIGN_IN, 'Advanced', 'AI enrichment', 'Tools']);

// The core plugins that can use the AWS credentials of the machine Marmot runs on. Compare whole ids only: a plugin published under its author's name, such as "kelp-data/s3", is another plugin and never gets those credentials.
export const AWS_PLUGINS = ['s3', 'sns', 'sqs', 'dynamodb', 'kinesis'];

export function isRunning(status: string | undefined): boolean {
	return status === 'running' || status === 'claimed' || status === 'pending';
}

// Job statuses mapped onto the design system's run states
export function stripStatus(status: string | undefined): StripRun['status'] {
	switch (status) {
		case 'succeeded':
			return 'succeeded';
		case 'failed':
			return 'failed';
		case 'running':
		case 'claimed':
			return 'running';
		case 'pending':
			return 'queued';
		default:
			return 'skipped';
	}
}

export function pillState(
	status: string | undefined
): 'failed' | 'running' | 'queued' | 'cancelled' | 'succeeded' {
	switch (status) {
		case 'failed':
			return 'failed';
		case 'running':
		case 'claimed':
			return 'running';
		case 'pending':
			return 'queued';
		case 'cancelled':
			return 'cancelled';
		default:
			return 'succeeded';
	}
}

export function runDurationMs(run: Pick<JobRun, 'started_at' | 'finished_at'>): number | null {
	if (!run.started_at) return null;
	const end = run.finished_at ? new Date(run.finished_at).getTime() : Date.now();
	return Math.max(0, end - new Date(run.started_at).getTime());
}

export function toStripRun(run: JobRun): StripRun {
	return {
		id: run.id,
		status: stripStatus(run.status),
		startedAt: run.started_at ?? run.created_at,
		durationMs: runDurationMs(run) ?? undefined
	};
}

// "412 ms", "41 s", "3 min 12 s", "2 h 5 min", with non-breaking spaces before units
export function formatRunDuration(ms: number | null | undefined): string {
	if (ms === null || ms === undefined) return '';
	if (ms < 1_000) return `${Math.round(ms)}\u00a0ms`;
	const s = Math.round(ms / 1_000);
	if (s < 60) return `${s}\u00a0s`;
	const min = Math.floor(s / 60);
	if (min < 60) return s % 60 ? `${min}\u00a0min ${s % 60}\u00a0s` : `${min}\u00a0min`;
	const h = Math.floor(min / 60);
	return min % 60 ? `${h}\u00a0h ${min % 60}\u00a0min` : `${h}\u00a0h`;
}

// "27 Oct, 02:00", the way runs are named in the table and the drawer
export function formatStamp(iso: string): string {
	return new Date(iso).toLocaleString(dateLocale(), {
		day: 'numeric',
		month: 'short',
		hour: '2-digit',
		minute: '2-digit'
	});
}

export function describeCron(cron: string | undefined): string {
	if (!cron) return m.runs_schedule_manual();
	try {
		return cronstrue
			.toString(regularCron(cron), { locale: getLocale(), use24HourTimeFormat: true })
			.replace(/^On the hour, every/, 'Every');
	} catch {
		return cron;
	}
}

// Who started a run, in plain words: the scheduler and Marmot itself are not people
export function startedBy(createdBy: string | undefined): string {
	if (!createdBy || createdBy === 'scheduler') return m.plugins_run_by_schedule();
	if (createdBy === 'system') return m.plugins_run_by_marmot();
	return createdBy;
}

export function initializeConfigDefaults(fields: ConfigField[], configObj: ConfigObject = {}) {
	for (const field of fields) {
		if (field.type === 'object' && field.is_array) {
			configObj[field.name] = [];
		} else if (field.type === 'object' && field.fields) {
			const nested: ConfigObject = {};
			configObj[field.name] = nested;
			initializeConfigDefaults(field.fields, nested);
		} else if (field.type === 'multiselect') {
			configObj[field.name] = defaultList(field);
		} else if (field.default !== undefined && field.default !== null) {
			configObj[field.name] = field.default as ConfigValue;
		}
	}
	return configObj;
}

const AWS_KEYS = ['id', 'profile', 'role_arn'];

// A plugin's spec holds the default of a list as JSON text
function defaultList(field: ConfigField): ConfigValue[] {
	let list = field.default;
	if (typeof list === 'string') {
		try {
			list = JSON.parse(list);
		} catch {
			return [];
		}
	}
	return Array.isArray(list) ? [...list] : [];
}

export function fillMissingDefaults(fields: ConfigField[], configObj: ConfigObject) {
	for (const field of fields) {
		if (field.type === 'object' && field.is_array) {
			if (!Array.isArray(configObj[field.name])) configObj[field.name] = [];
		} else if (field.type === 'object' && field.fields) {
			const group = configObj[field.name];
			if (!group || typeof group !== 'object') configObj[field.name] = {};
			else if (
				field.name === 'tls' &&
				field.fields.some((f) => f.name === 'enabled' && f.default === true) &&
				!('enabled' in group) &&
				!Object.values(group).some(Boolean)
			)
				// An empty tls, as this form once wrote it, leaves TLS off, while one that is missing leaves it on
				(group as ConfigObject).enabled = false;
			fillMissingDefaults(field.fields, configObj[field.name] as ConfigObject);
		} else if (field.type === 'multiselect') {
			if (!Array.isArray(configObj[field.name]))
				configObj[field.name] = configObj[field.name] === undefined ? defaultList(field) : [];
		} else if (field.name === 'use_default' && AWS_KEYS.some((key) => configObj[key])) {
			// The plugin uses the saved keys, which this switch would hide
			continue;
		} else if (
			field.default !== undefined &&
			field.default !== null &&
			configObj[field.name] === undefined
		) {
			configObj[field.name] = field.default as ConfigValue;
		}
	}
}

/** Whether a field's show_when condition holds. The setting it names is beside the field or at the top level. */
export function conditionHolds(
	{ field, value, operator }: NonNullable<ConfigField['show_when']>,
	beside: ConfigObject,
	root: ConfigObject = beside
): boolean {
	const actual = beside[field] ?? root[field];
	const text = actual === undefined || actual === null ? '' : String(actual);
	switch (operator) {
		case 'set':
			return text !== '';
		case 'unset':
			return text === '';
		case 'not_equals':
			return text !== value;
		default:
			return text === value;
	}
}

// Fields hidden by a show_when condition are not sent, so a plugin never sees settings for a mode it is not in
export function cleanConfigForSubmit(configObj: ConfigObject, fields: ConfigField[]): ConfigObject {
	const cleaned = { ...configObj };
	for (const field of fields) {
		if (field.show_when && !conditionHolds(field.show_when, configObj)) {
			delete cleaned[field.name];
		}
	}
	return cleaned;
}

// What the server's own credentials leave in use: where the service is and the role assumed next, by its deprecated names too
const BESIDE_DEFAULT = new Set([
	'use_default',
	'region',
	'endpoint',
	'then_assume',
	'role',
	'role_external_id'
]);

/** Takes out the keys that the server's own credentials, chosen beside them, hide from the form. */
function withoutHiddenKeys(
	config: ConfigObject,
	fields: ConfigField[],
	chosen: (path: string) => boolean
): ConfigObject {
	const out = { ...config };
	for (const field of fields) {
		const group = out[field.name];
		if (!isGroup(group) || group.use_default !== true || !chosen(`${field.name}.use_default`))
			continue;
		const kept = Object.entries(group).filter(([name]) => BESIDE_DEFAULT.has(name));
		out[field.name] = Object.fromEntries(kept);
	}
	return out;
}

/** The settings of a new pipeline as they are sent. An encryption switch that is off as the plugin has it is left out, as a plugin that turns it on by itself refuses a config that says off. */
export function configToCreate(
	config: ConfigObject,
	fields: ConfigField[] | null | undefined
): ConfigObject {
	const cleaned = withoutHiddenKeys(
		cleanConfigForSubmit(config, fields ?? []),
		fields ?? [],
		() => true
	);
	for (const f of fields ?? []) {
		if (isOffByDefault(f) && cleaned[f.name] === false) delete cleaned[f.name];
	}
	return cleaned;
}

/** A config that says of each secret only that it is filled in, for a question about the settings that needs none of them. */
export function withoutSecrets(
	config: ConfigObject,
	fields: ConfigField[] | null | undefined
): ConfigObject {
	const out: ConfigObject = { ...config };
	for (const f of fields ?? []) {
		const value = out[f.name];
		if (!value) continue;
		if (f.sensitive || f.type === 'password') out[f.name] = 'set';
		else if (f.fields && Array.isArray(value))
			out[f.name] = (value as ConfigObject[]).map((v) => withoutSecrets(v, f.fields));
		else if (f.fields) out[f.name] = withoutSecrets(value as ConfigObject, f.fields);
	}
	return out;
}

/** A saved pipeline's settings while they are edited. */
export interface EditedConfig {
	/** As the server gave them. */
	saved: ConfigObject;
	/** As the form first showed them, with the defaults in place of what was not saved. */
	shown: ConfigObject;
}

/** Whether Marmot looks for joins between the tables of a plugin's sources, as joinPlugins of the server has them. */
export const findsJoins = (pluginId: string) => ['postgresql', 'timescale'].includes(pluginId);

/** What to send of a switch: nothing unless somebody moved it, so that an old page never undoes what another person chose meanwhile. */
export function changedSwitch(loaded: boolean | undefined, now: boolean | undefined) {
	return now === loaded ? undefined : now;
}

/** Fills the form for a saved pipeline. A default is only shown: configToSave leaves it out again until somebody chooses it. */
export function openConfig(
	stored: ConfigObject | null | undefined,
	spec: ConfigField[] | null | undefined
): EditedConfig & { config: ConfigObject } {
	const saved = stored ?? {};
	const config = structuredClone(saved);
	const filter = config.filter as { include?: string[]; exclude?: string[] } | null | undefined;
	config.tags = config.tags ?? [];
	config.external_links = config.external_links ?? [];
	config.filter = { ...filter, include: filter?.include ?? [], exclude: filter?.exclude ?? [] };
	fillMissingDefaults(spec ?? [], config);
	detectSourceType(spec, config);
	return { saved, shown: structuredClone(config), config };
}

/** The settings to send for an edited pipeline. What nobody touched goes back as it was saved, and a default that was not saved is not sent, since nobody agreed to it by changing something else. touched holds the paths of the edited fields: one switched off and on again counts as chosen. */
export function configToSave(
	config: ConfigObject,
	{ saved, shown }: EditedConfig,
	touched: string[],
	fields: ConfigField[]
): ConfigObject {
	return keepUntouched(
		withoutHiddenKeys(cleanConfigForSubmit(config, fields), fields, (path) =>
			touched.includes(path)
		),
		cleanConfigForSubmit(shown, fields),
		shown,
		saved,
		touched,
		''
	);
}

const isGroup = (value: ConfigValue): value is ConfigObject =>
	!!value && typeof value === 'object' && !Array.isArray(value);
const isSame = (a: ConfigValue, b: ConfigValue) => JSON.stringify(a) === JSON.stringify(b);

const isEmpty = (value: ConfigValue) =>
	value === undefined ||
	value === null ||
	value === '' ||
	(Array.isArray(value) && value.length === 0);

/** Whether nothing was chosen in a group: its settings are those the form opened with, and one typed and emptied again counts as never filled in. */
const nothingChosen = (
	value: ConfigObject,
	shown: ConfigObject,
	touched: string[],
	prefix: string
): boolean =>
	[...new Set([...Object.keys(value), ...Object.keys(shown)])].every((key) => {
		const now = value[key];
		const then = shown[key];
		const path = prefix + key;
		if (isEmpty(now) && isEmpty(then)) return true;
		if (isGroup(now) && isGroup(then) && !touched.includes(path))
			return nothingChosen(now, then, touched, `${path}.`);
		return isSame(now, then) && !touched.some((t) => t === path || t.startsWith(`${path}[`));
	});

function keepUntouched(
	config: ConfigObject,
	// What was sent of the form as it opened, and all it showed, which differ by the fields a condition hid
	sent: ConfigObject,
	shown: ConfigObject,
	saved: ConfigObject,
	touched: string[],
	prefix: string
): ConfigObject {
	const out: ConfigObject = {};
	// The saved order comes first, so a config nobody touched is the same text
	for (const key of new Set([...Object.keys(saved), ...Object.keys(config)])) {
		const path = prefix + key;
		const value = config[key];
		const had = saved[key] !== undefined;
		const wasTouched = touched.some(
			(t) => t === path || t.startsWith(`${path}.`) || t.startsWith(`${path}[`)
		);
		if (!wasTouched && (isSame(value, shown[key]) || (had && isSame(value, sent[key])))) {
			if (had) out[key] = saved[key];
			// Without it the plugin tells from the settings beside it whether TLS is on, which may differ from what the form shows
			else if (path === 'tls.enabled' && typeof value === 'boolean') out[key] = value;
		} else if (isGroup(value) && isGroup(shown[key]) && !touched.includes(path)) {
			const before = saved[key];
			// A group that was not saved and in which nothing was chosen says nothing, while an empty one can mean something else to the plugin
			if (!before && nothingChosen(value, shown[key], touched, `${path}.`)) {
				if (had) out[key] = before;
				continue;
			}
			out[key] = keepUntouched(
				value,
				shown[key],
				shown[key],
				isGroup(before) ? before : {},
				touched,
				`${path}.`
			);
		} else if (value !== undefined) {
			out[key] = value;
		}
	}
	return out;
}

export function shouldHideField(
	field: ConfigField,
	configObj: ConfigObject,
	rootConfig?: ConfigObject
): boolean {
	// A checked use_default sibling (AWS default credentials) makes the explicit fields beside it moot, but for the role assumed with them
	if (configObj.use_default === true && !['use_default', 'then_assume'].includes(field.name))
		return true;
	return !!field.show_when && !conditionHolds(field.show_when, configObj, rootConfig);
}

/** Whether everything a source needs before it can be asked anything has been filled in. */
export function hasRequired(spec: ConfigField[] | null | undefined, config: ConfigObject): boolean {
	return !spec?.some(
		(f) =>
			f.required &&
			!f.hidden &&
			!shouldHideField(f, config) &&
			[undefined, null, ''].includes(config[f.name] as string)
	);
}

// Plugins that read files say where from with source_type, which follows from the paths people type
export function detectSourceType(spec: ConfigField[] | null | undefined, config: ConfigObject) {
	if (!spec?.some((f) => f.name === 'source_type')) return;
	let detected = 'local';
	for (const field of spec) {
		if (field.hidden || field.type !== 'string') continue;
		const val = config[field.name];
		if (typeof val !== 'string') continue;
		if (val.startsWith('s3://')) {
			detected = 's3';
			break;
		}
		if (val.startsWith('git::')) {
			detected = 'git';
			break;
		}
	}
	config.source_type = detected;
}

// The label of the setting an error path such as tools.max_series or filter.include[0] names, or undefined when the plugin declares no such setting
export function fieldLabel(
	spec: ConfigField[] | null | undefined,
	path: string
): string | undefined {
	let fields = spec ?? [];
	let label: string | undefined;
	for (const name of path.split(/[.[\]]/).filter((s) => s && !/^\d+$/.test(s))) {
		const field = fields.find((f) => f.name === name);
		if (!field) break;
		label = field.label || field.name;
		fields = field.fields ?? [];
	}
	return label;
}

// What the server shows in place of a secret it keeps
const KEPT = '********';

/** The labels of the secrets that are sent back as the server keeps them. */
export function keptSecrets(config: ConfigObject, fields: ConfigField[]): string[] {
	const isKept = (value: ConfigValue | undefined): boolean =>
		value === KEPT || (!!value && typeof value === 'object' && Object.values(value).some(isKept));
	const labels = fields.flatMap((f) => {
		const value = config[f.name];
		if (f.sensitive || f.type === 'password') return isKept(value) ? [f.label || f.name] : [];
		return [value]
			.flat()
			.flatMap((v) =>
				isGroup(v as ConfigValue) ? keptSecrets(v as ConfigObject, f.fields ?? []) : []
			);
	});
	return [...new Set(labels)];
}

// The settings every plugin has, which say nothing of how a source is reached
const SHARED = ['tags', 'external_links', 'filter'];

// What of a config the server compares before it reuses a secret: everything but the secrets and what is empty
function comparable(config: ConfigObject, fields: ConfigField[]): ConfigObject {
	const out: ConfigObject = {};
	for (const [name, value] of Object.entries(config)) {
		const field = fields.find((f) => f.name === name);
		if (field?.sensitive || field?.type === 'password' || isEmpty(value)) continue;
		const inner = (v: ConfigValue): ConfigValue =>
			isGroup(v) ? comparable(v, field?.fields ?? []) : v;
		out[name] = Array.isArray(value) ? (value.map(inner) as ConfigValue) : inner(value);
	}
	return out;
}

// The paths of the settings that are neither as they were saved nor as the form first showed them
function changedPaths(
	now: ConfigObject,
	saved: ConfigObject,
	shown: ConfigObject,
	prefix = ''
): string[] {
	const group = (v: ConfigValue): ConfigObject => (isGroup(v) ? v : {});
	return [...new Set([...Object.keys(now), ...Object.keys(saved)])].flatMap((name) => {
		if (isGroup(now[name]) || isGroup(saved[name]))
			return changedPaths(
				group(now[name]),
				group(saved[name]),
				group(shown[name]),
				`${prefix}${name}.`
			);
		return isSame(now[name], saved[name]) || isSame(now[name], shown[name]) ? [] : [prefix + name];
	});
}

/** The secrets the server takes again with sent, the settings about to be saved, and whether that is because one of widens changed: a tool that is on and changes things goes by those. Those in free it lets change beside a kept secret. */
export function askedAgain(
	sent: ConfigObject,
	{ saved, shown }: EditedConfig,
	{ widens, free }: { widens: string[]; free: string[] },
	fields: ConfigField[]
): { secrets: string[]; widened: boolean } {
	const changed = changedPaths(
		comparable(sent, fields),
		comparable(saved, fields),
		comparable(shown, fields)
	).filter((path) => !free.includes(path) && !SHARED.includes(path.split('.')[0]));
	return {
		secrets: changed.length > 0 ? keptSecrets(sent, fields) : [],
		widened: changed.some((path) => widens.includes(path))
	};
}

/** The object that holds the setting at a dotted path, and its name there. */
export function holderOf(config: ConfigObject, path: string): [ConfigObject, string] {
	const parts = path.split('.');
	const name = parts.pop() ?? path;
	let holder = config;
	for (const part of parts) {
		if (!isGroup(holder[part])) holder[part] = {};
		holder = holder[part] as ConfigObject;
	}
	return [holder, name];
}

// Whether the form shows a setting's field, so its error is highlighted there
export function fieldShown(path: string): boolean {
	const el = document.querySelector(`[data-field-path="${CSS.escape(path)}"]`);
	return !!el && el.getClientRects().length > 0;
}

// The errors on settings the form does not show, such as one a sign-in method fills in or a runner-only group, each told with its setting's label, so an error is never left to a highlight nobody can see
export function unshownErrors(
	errors: { field: string; message: string }[],
	spec: ConfigField[] | null | undefined,
	shown: (path: string) => boolean = fieldShown
): string[] {
	return errors
		.filter((e) => !shown(e.field))
		.map((e) => {
			const label = fieldLabel(spec, e.field);
			return !label || e.message.toLowerCase().startsWith(label.toLowerCase())
				? e.message
				: m.pipelines_error_setting({ label, message: e.message });
		});
}

/** The setting a sentence from the server names by its label, so a person can be taken to it. The longest label wins, as "Query Database" also holds "Database". Plugins differ in the capitals of a label of several words, while a lone word must match exactly, as "database" is also just a word. */
export function fieldNamedIn(
	sentence: string,
	spec: ConfigField[] | null | undefined
): ConfigField | undefined {
	const words = ` ${sentence.replace(/[.,:;()]/g, ' ')} `;
	return (spec ?? [])
		.filter(
			({ label }) =>
				label &&
				(words.includes(` ${label} `) ||
					(label.includes(' ') && words.toLowerCase().includes(` ${label.toLowerCase()} `)))
		)
		.sort((a, b) => b.label.length - a.label.length)[0];
}

// Fields of a plugin's spec split into the ungrouped connection essentials and its named groups, in display order
export function groupFields(spec: ConfigField[] | null | undefined) {
	const fields = (spec ?? []).filter((f) => !BASE_FIELDS.has(f.name) && !f.hidden);
	// Signing in through a cloud stands in for the password, and most databases are not in one, so it gets a folded group of its own
	const hasPassword = fields.some((f) => f.name === 'password');
	const groupOf = (f: ConfigField) =>
		f.group || (hasPassword && f.type === 'object' && CLOUDS.has(f.name) ? CLOUD_SIGN_IN : '');
	const groups: { name: string; fields: ConfigField[] }[] = [];
	for (const field of fields) {
		const name = groupOf(field);
		if (!name) continue;
		let group = groups.find((g) => g.name === name);
		if (!group) groups.push((group = { name, fields: [] }));
		group.fields.push(field);
	}
	const rank = (name: string) => {
		const i = GROUP_ORDER.indexOf(name);
		return i === -1 ? GROUP_ORDER.length : i;
	};
	groups.sort((a, b) => rank(a.name) - rank(b.name));
	return { essentials: fields.filter((f) => !groupOf(f)), groups };
}

// Starts the plugin with these settings and reports what it could see, writing nothing; a pipeline being edited sends its id so masked secrets are tested with their stored values, and its name is who a source that trusts Marmot sees
export async function testConnection(
	pluginId: string,
	config: ConfigObject,
	{ scheduleId, name, signal }: { scheduleId?: string; name?: string; signal?: AbortSignal } = {}
): Promise<ConnectionTestResponse> {
	const res = await fetchApi('/ingestion/test-connection', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ plugin_id: pluginId, config, schedule_id: scheduleId, name }),
		signal
	});
	if (!res.ok) {
		const data = await res.json().catch(() => ({}));
		throw new Error(data.error || m.pipelines_test_error());
	}
	return res.json();
}

// "Database, Table and Column", in the reader's language; English follows the British style, without a serial comma
export function formatList(items: string[]): string {
	const locale = getLocale() === 'en' ? 'en-GB' : getLocale();
	try {
		return new Intl.ListFormat(locale, { type: 'conjunction' }).format(items);
	} catch {
		return items.join(', ');
	}
}
