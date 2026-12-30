import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ConfigField, ConfigObject } from './pipeline.ts';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('$app/') || specifier.endsWith('/lib/api.ts'))
			return {
				url: 'data:text/javascript,export const resolve=(p)=>p;export const goto=()=>{};export const browser=false;export const fetchApi=()=>{};',
				shortCircuit: true
			};
		try {
			return next(specifier, context);
		} catch (err) {
			if (/^[.#]/.test(specifier) && !specifier.endsWith('.ts'))
				return next(`${specifier}.ts`, context);
			throw err;
		}
	}
});

const {
	askedAgain,
	changedSwitch,
	cleanConfigForSubmit,
	configToCreate,
	configToSave,
	CLOUD_SIGN_IN,
	FOLDED_GROUPS,
	fieldNamedIn,
	groupFields,
	hasRequired,
	holderOf,
	openConfig,
	refusedLogin,
	shouldHideField,
	withoutDetails,
	withoutSecrets
} = await import('./pipeline.ts');

const field = (name: string, type = 'string', group?: string) =>
	({
		name,
		type,
		group,
		label: name,
		description: '',
		required: false,
		sensitive: false
	}) as ConfigField;
const names = (fields: ConfigField[]) => fields.map((f) => f.name);

test('a database’s cloud sign-in is folded away from the connection fields', () => {
	const { essentials, groups } = groupFields([
		field('host'),
		field('password', 'password'),
		field('aws', 'object'),
		field('gcp', 'object'),
		field('include_columns', 'bool', 'Discovery'),
		field('ssl_mode', 'string', 'Authentication')
	]);
	assert.deepEqual(names(essentials), ['host', 'password']);
	assert.deepEqual(
		groups.map((g) => g.name),
		['Authentication', CLOUD_SIGN_IN, 'Discovery']
	);
	assert.deepEqual(names(groups[1].fields), ['aws', 'gcp']);
	assert.ok(FOLDED_GROUPS.has(CLOUD_SIGN_IN));
});

test('a cloud’s settings stay where they are when they are the only way in, or the plugin places them', () => {
	assert.deepEqual(names(groupFields([field('host'), field('aws', 'object')]).essentials), [
		'host',
		'aws'
	]);
	const placed = groupFields([field('password', 'password'), field('aws', 'object', 'Advanced')]);
	assert.deepEqual(
		placed.groups.map((g) => g.name),
		['Advanced']
	);
});

test('a warning leads to the setting it names, and to none when it names none', () => {
	const spec = [
		{ ...field('database'), label: 'Database' },
		{ ...field('query_database'), label: 'Query Database' },
		{ ...field('host'), label: 'Host' }
	];
	const warning =
		'Tables were found in several databases: billing, shop. Queries run in postgres unless you set Query Database.';
	assert.equal(fieldNamedIn(warning, spec)?.name, 'query_database');
	assert.equal(fieldNamedIn('Hosts answer slowly.', spec), undefined);
	assert.equal(fieldNamedIn('Found in one database.', spec), undefined);
	assert.equal(
		fieldNamedIn(warning, [{ ...field('query_database'), label: 'Query database' }])?.name,
		'query_database'
	);
	assert.equal(fieldNamedIn(warning, undefined), undefined);
});

test('a field shows and is sent as its condition says', () => {
	const when = (name: string, on: string, operator?: string, value = '') =>
		({ ...field(name), show_when: { field: on, value, operator } }) as ConfigField;
	const spec = [
		when('token', 'connection', 'unset'),
		when('token_type', 'token', 'set'),
		when('ca_file', 'secure', undefined, 'true'),
		when('uri', 'catalog_type', 'not_equals', 'glue')
	];
	const all = { token: 't', token_type: 'oauth', ca_file: '/ca.pem', uri: 'u', secure: true };
	assert.deepEqual(cleanConfigForSubmit(all, spec), all);
	assert.deepEqual(
		cleanConfigForSubmit({ ...all, connection: 'c', secure: false, catalog_type: 'glue' }, spec),
		{ token_type: 'oauth', connection: 'c', secure: false, catalog_type: 'glue' }
	);
	assert.equal(shouldHideField(spec[0], {}), false);
	assert.equal(shouldHideField(spec[0], {}, { connection: 'c' }), true);
	assert.equal(shouldHideField(spec[1], {}), true);
});

const editSpec = [
	field('owner'),
	field('path'),
	{ ...field('source_type'), hidden: true, default: 'local' },
	{ ...field('find_sources', 'bool'), default: true },
	{ ...field('include_branches', 'bool'), default: true },
	{
		...field('branches'),
		default: 'active',
		show_when: { field: 'include_branches', value: 'true' }
	},
	{ ...field('days', 'int'), default: 30 },
	field('repositories', 'multiselect'),
	{
		...field('tools', 'object'),
		fields: [
			{ ...field('enabled', 'bool'), default: false },
			{ ...field('limit', 'int'), default: 10 }
		]
	},
	{ ...field('rules', 'object'), is_array: true, fields: [field('name')] }
] as ConfigField[];

test('a pipeline saved without touching its settings keeps them byte for byte', () => {
	for (const saved of [
		{},
		{ owner: 'acme', token: '********' },
		// Dependent on a default, hidden by a condition, unknown to the plugin, empty and in an order of their own
		{ zone: 'eu', branches: 'all', owner: 'acme', filter: { exclude: ['x'] }, tags: null },
		{ include_branches: false, branches: 'all', tools: { limit: 5 }, rules: [{ name: 'a' }] },
		{ path: 's3://bucket', days: 0, repositories: null, tools: {}, find_sources: null }
	]) {
		const before = JSON.stringify(saved);
		const { config, ...opened } = openConfig(saved, editSpec);
		assert.equal(config.find_sources ?? true, true);
		assert.equal(JSON.stringify(configToSave(config, opened, [], editSpec)), before);
		assert.equal(JSON.stringify(saved), before);
	}
});

test('an edit sends what was edited and no default beside it', () => {
	interface Form extends ConfigObject {
		tools: ConfigObject;
		rules: ConfigObject[];
		tags: string[];
	}
	const edit = (saved: ConfigObject, change: (c: Form) => string[]) => {
		const { config: filled, ...opened } = openConfig(saved, editSpec);
		const config = filled as Form;
		assert.equal(config.days, 30);
		return configToSave(config, opened, change(config), editSpec);
	};
	const owner = { owner: 'acme' };
	// Switched off and on again, so the same value is now a choice
	assert.deepEqual(
		edit(owner, () => ['find_sources']),
		{ ...owner, find_sources: true }
	);
	assert.deepEqual(
		edit(owner, (c) => ((c.find_sources = false), ['find_sources'])),
		{ ...owner, find_sources: false }
	);
	assert.deepEqual(
		edit(owner, (c) => ((c.tools.enabled = true), ['tools.enabled'])),
		{ ...owner, tools: { enabled: true } }
	);
	assert.deepEqual(
		edit({ ...owner, tools: { limit: 5 } }, (c) => ((c.tools.enabled = true), ['tools.enabled'])),
		{ ...owner, tools: { limit: 5, enabled: true } }
	);
	assert.deepEqual(
		edit(owner, (c) => (c.rules.push({ name: '' }), ['rules'])),
		{ ...owner, rules: [{ name: '' }] }
	);
	// Set by a button that names no field
	assert.deepEqual(
		edit(owner, (c) => (c.tags.push('data'), [])),
		{ ...owner, tags: ['data'] }
	);
	assert.deepEqual(
		edit(owner, (c) => (delete c.owner, [])),
		{}
	);
	// A field its mode hides goes, and one that is shown stays though its mode is only a default
	assert.deepEqual(
		edit({ branches: 'all' }, (c) => ((c.include_branches = false), ['include_branches'])),
		{ include_branches: false }
	);
	assert.deepEqual(
		edit({ branches: 'all' }, (c) => ((c.owner = 'acme'), ['owner'])),
		{ branches: 'all', owner: 'acme' }
	);
});

test('the form shows TLS as the Kafka plugin takes it, and an edit beside it does not change that', () => {
	const spec = [
		{
			...field('tls', 'object'),
			fields: [{ ...field('enabled', 'bool'), default: true }, field('ca_cert_path')]
		}
	] as ConfigField[];
	const addCertificate = (saved: ConfigObject) => {
		const { config, ...opened } = openConfig(saved, spec);
		const tls = config.tls as ConfigObject;
		const shown = tls.enabled;
		assert.deepEqual(configToSave(config, opened, [], spec), saved);
		tls.ca_cert_path = '/ca.pem';
		return [shown, configToSave(config, opened, ['tls.ca_cert_path'], spec).tls];
	};
	const on = [true, { enabled: true, ca_cert_path: '/ca.pem' }];
	assert.deepEqual(addCertificate({}), on);
	assert.deepEqual(addCertificate({ tls: null }), on);
	assert.deepEqual(addCertificate({ tls: { ca_cert_path: '/old.pem' } }), on);
	const off = [false, { enabled: false, ca_cert_path: '/ca.pem' }];
	assert.deepEqual(addCertificate({ tls: {} }), off);
	assert.deepEqual(addCertificate({ tls: { ca_cert_path: '' } })[0], false);
	assert.deepEqual(addCertificate({ tls: { enabled: false } }), off);
	// Typed and emptied again, the group is as it was: not there
	for (const saved of [{}, { tls: null }] as ConfigObject[]) {
		const { config, ...opened } = openConfig(saved, spec);
		(config.tls as ConfigObject).ca_cert_path = '';
		assert.deepEqual(configToSave(config, opened, ['tls.ca_cert_path'], spec), saved);
	}
});

const guarded = [
	{ ...field('host'), label: 'Host' },
	{ ...field('port', 'int'), default: 443 },
	{ ...field('token', 'password'), label: 'Token' },
	{ ...field('auth', 'object'), fields: [{ ...field('key'), label: 'Key', sensitive: true }] },
	{
		...field('tools', 'object'),
		fields: [field('books', 'multiselect'), field('read_books', 'bool')]
	},
	{ ...field('filter', 'object'), fields: [field('include', 'multiselect')] }
] as ConfigField[];
const kept = { host: 'a', token: '********', auth: { key: '********' }, tools: { books: ['a'] } };
const asksAgain = (
	change: (config: ConfigObject) => void,
	{ saved = kept as ConfigObject, widens = [] as string[], free = [] as string[] } = {}
) => {
	const { config, ...opened } = openConfig(saved, guarded);
	change(config);
	return askedAgain(configToSave(config, opened, [], guarded), opened, { widens, free }, guarded);
};

test('a changed list that a switched on change goes by asks for the kept secrets again', () => {
	const lists = { widens: ['tools.books'] };
	const add = (config: ConfigObject) => ((config.tools as ConfigObject).books = ['a', 'b']);
	assert.deepEqual(asksAgain(add, lists), { secrets: ['Token', 'Key'], widened: true });
	assert.deepEqual(asksAgain(add, { free: ['tools.books'] }).secrets, [], 'only reads go by it');
	assert.deepEqual(asksAgain(add), { secrets: ['Token', 'Key'], widened: false });
	assert.deepEqual(
		asksAgain((c) => (add(c), (c.token = 'new')), lists).secrets,
		['Key'],
		'one is entered'
	);
	assert.deepEqual(asksAgain((c) => (add(c), (c.token = 'new'), (c.auth = {})), lists).secrets, []);
	assert.deepEqual(
		asksAgain((c) => ((c.tools as ConfigObject).books = []), {
			saved: { token: '********' },
			...lists
		}).secrets,
		[],
		'nothing was added'
	);
});

test('any other changed setting asks for the kept secrets again before it is saved', () => {
	const both = ['Token', 'Key'];
	for (const [what, change, want] of [
		['nothing', () => {}, []],
		['the host', (c) => (c.host = 'b'), both],
		['a setting with a default', (c) => (c.port = 80), both],
		['a switch beside the lists', (c) => ((c.tools as ConfigObject).read_books = true), both],
		['the host and back', (c) => ((c.host = 'b'), (c.host = 'a')), []],
		['tags', (c) => (c.tags = ['x']), []],
		['a filter', (c) => ((c.filter as ConfigObject).include = ['x']), []],
		['a secret alone', (c) => (c.token = 'new'), []]
	] as [string, (config: ConfigObject) => void, string[]][])
		assert.deepEqual(asksAgain(change), { secrets: want, widened: false }, what);
	assert.deepEqual(asksAgain((c) => (c.host = 'b'), { saved: { host: 'a' } }).secrets, []);
});

test('a setting in a group is changed where it stands, and its group is made when there is none', () => {
	const config: ConfigObject = { tls: { enabled: true, ca_cert_path: '/ca.pem' }, port: 1 };
	for (const [path, value] of [
		['tls.enabled', false],
		['port', 2],
		['proxy.enabled', false]
	] as const) {
		const [holder, name] = holderOf(config, path);
		holder[name] = value;
	}
	assert.deepEqual(config, {
		tls: { enabled: false, ca_cert_path: '/ca.pem' },
		port: 2,
		proxy: { enabled: false }
	});
});

test('only a login that was certainly turned down counts as refused', () => {
	const failed = (error: string) => ({
		succeeded: false,
		error,
		duration_ms: 1,
		assets: 0,
		tables: 0,
		lineage: 0
	});
	for (const error of [
		'FATAL: password authentication failed for user "marmot" (SQLSTATE 28P01)',
		"Error 1045 (28000): Access denied for user 'marmot'@'10.0.0.2' (using password: YES)",
		"mssql: login error: Login failed for user 'marmot'.",
		'connection() error: auth error: (AuthenticationFailed) Authentication failed.',
		'WRONGPASS invalid username-password pair or user is disabled.',
		'unexpected status 401: unauthorized'
	])
		assert.ok(refusedLogin(failed(error)), error);
	for (const error of [
		'dial tcp 10.0.0.5:5432: connect: connection refused',
		'context deadline exceeded',
		'tls error: server refused TLS connection',
		"Error 1044 (42000): Access denied for user 'marmot'@'%' to database 'shop'",
		'lookup db.internal: no such host',
		'dial tcp 10.0.0.5:401: i/o timeout'
	])
		assert.ok(!refusedLogin(failed(error)), error);
	// A long answer made to be slow to search costs no more than a short one
	const start = performance.now();
	assert.ok(!refusedLogin(failed('access denied for user '.repeat(400_000))));
	assert.ok(performance.now() - start < 1000);
	assert.ok(!refusedLogin({ ...failed('authentication failed'), timed_out: true }));
	assert.ok(!refusedLogin(undefined));
});

test('a look at the connection leaves out details and nothing that is listed', () => {
	const field = (name: string, type = 'bool') => ({ name, type, label: name }) as ConfigField;
	const spec = [
		'include_columns',
		'discover_foreign_keys',
		'enable_metrics',
		'include_column_lineage',
		'include_databases',
		'include_pages',
		'verify_ssl'
	].map((name) => field(name));
	const config = { host: 'db.internal', include_columns: true, include_pages: true };
	assert.deepEqual(withoutDetails([...spec, field('include_content', 'string')], config), {
		host: 'db.internal',
		include_columns: false,
		discover_foreign_keys: false,
		enable_metrics: false,
		include_column_lineage: false,
		include_pages: true
	});
	assert.equal(config.include_columns, true);
});

test('a switch is sent only when somebody moved it, so an old page never undoes what another person chose', () => {
	assert.equal(changedSwitch(true, true), undefined);
	assert.equal(changedSwitch(false, false), undefined);
	assert.equal(changedSwitch(undefined, undefined), undefined);
	assert.equal(changedSwitch(true, false), false);
	assert.equal(changedSwitch(false, true), true);
	assert.equal(changedSwitch(undefined, false), false);
});

test('an encryption switch is sent as off only where the plugin has it on', () => {
	const off = { ...field('tls', 'bool'), default: false };
	const on = { ...field('secure', 'bool'), default: true };
	const other = { ...field('include_views', 'bool'), default: false };
	assert.deepEqual(
		configToCreate({ tls: false, secure: false, include_views: false, api_key: 'k' }, [
			off,
			on,
			other,
			field('api_key', 'password')
		]),
		{ secure: false, include_views: false, api_key: 'k' }
	);
	assert.deepEqual(configToCreate({ tls: true }, [off]), { tls: true });
});

test('a question about the settings says of a secret only that it is filled in', () => {
	const secret = { ...field('token', 'password'), sensitive: true };
	const nested = { ...field('tls', 'object'), fields: [{ ...field('key'), sensitive: true }] };
	const listed = { ...field('apps', 'array'), fields: [secret, field('name')] };
	const config = {
		host: 'h',
		token: 's3cret',
		tls: { key: 's3cret', on: true },
		apps: [{ token: 's3cret', name: 'a' }]
	} as unknown as ConfigObject;
	const asked = withoutSecrets(config, [field('host'), secret, nested, listed]);
	assert.deepEqual(asked, {
		host: 'h',
		token: 'set',
		tls: { key: 'set', on: true },
		apps: [{ token: 'set', name: 'a' }]
	});
	assert.equal(config.token, 's3cret', 'what is saved stays as it was');
	assert.deepEqual(withoutSecrets({ token: '' }, [secret]), { token: '' });
});

test('a connection is filled in once every field it needs and shows has a value', () => {
	const host = { ...field('host'), required: true };
	const port = { ...field('port', 'int'), required: true };
	const key = { ...field('key'), required: true, show_when: { field: 'mode', value: 'key' } };
	const spec = [host, port, key, field('note')];
	assert.equal(hasRequired(spec, {}), false);
	assert.equal(hasRequired(spec, { host: '', port: 0 }), false);
	assert.equal(hasRequired(spec, { host: 'h', port: 0 }), true, 'zero is a value');
	assert.equal(hasRequired(spec, { host: 'h', port: 1, mode: 'key' }), false);
	assert.equal(hasRequired(null, {}), true);
});
