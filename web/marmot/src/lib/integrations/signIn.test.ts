import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ConfigField, ConfigObject, ConfigValue } from '#components/runs/pipeline.ts';
import type { SignInMethod } from './signIn.ts';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('#lib/paraglide/') || specifier === '#lib/api.ts')
			return { url: `stub:${specifier}`, shortCircuit: true };
		return next(specifier, context);
	},
	load(url, context, next) {
		if (!url.startsWith('stub:')) return next(url, context);
		return {
			format: 'module',
			shortCircuit: true,
			source: 'export const m = {}; export const getLocale = () => "en"; export const fetchApi = 0;'
		};
	}
});

const {
	AS_SAVED,
	OTHER,
	anySet,
	applies,
	fillTrust,
	firstWay,
	foldsOthers,
	missingFor,
	offeredWays,
	switchTo,
	wayInUse,
	waysToSignIn
} = await import('./signIn.ts');
const {
	cleanConfigForSubmit,
	configToCreate,
	configToSave,
	initializeConfigDefaults,
	openConfig,
	shouldHideField
} = await import('#components/runs/pipeline.ts');

const field = (name: string, more: Partial<ConfigField> = {}): ConfigField => ({
	name,
	type: 'string',
	label: name,
	description: '',
	required: false,
	sensitive: false,
	...more
});
const secret = (name: string, more: Partial<ConfigField> = {}) =>
	field(name, { type: 'password', sensitive: true, ...more });
const audience = field('audience', { hidden: true });
const aws = (more: Partial<ConfigField> = {}) =>
	field('credentials', {
		type: 'object',
		fields: [
			field('use_default', { type: 'bool', default: true }),
			field('id'),
			secret('secret'),
			field('role_arn'),
			field('region'),
			field('endpoint'),
			field('then_assume', {
				type: 'object',
				fields: [field('role_arn'), field('external_id')]
			})
		],
		...more
	});
const awsRole: SignInMethod = {
	id: 'marmot',
	identity: 'marmot',
	fields: ['credentials.role_arn', 'credentials.region'],
	required: ['credentials.role_arn', 'credentials.region'],
	federation: { kind: 'cloud-sts', cloud: 'aws' }
};

// Settings and ways as the plugins of these names have them
const plugins: Record<string, { spec: ConfigField[]; signIn: SignInMethod[] }> = {
	grafana: {
		spec: [field('host', { required: true }), secret('api_key'), field('token_file'), audience],
		signIn: [
			{ id: 'marmot', identity: 'marmot', federation: { kind: 'bearer' } },
			{ id: 'token', label: 'Token', fields: ['api_key'], required: ['api_key'] },
			{ id: 'token_file', label: 'File', fields: ['token_file'], required: ['token_file'] }
		]
	},
	s3: { spec: [aws(), audience], signIn: [awsRole] },
	iceberg: {
		spec: [
			aws({ show_when: { field: 'catalog_type', value: 'glue' } }),
			audience,
			field('catalog_type'),
			secret('token')
		],
		signIn: [awsRole]
	},
	eventhubs: {
		spec: [
			audience,
			field('tenant_id'),
			field('client_id'),
			secret('client_secret'),
			secret('connection_string'),
			field('event_hubs', { type: 'multiselect' })
		],
		signIn: [
			{
				id: 'marmot',
				identity: 'marmot',
				fields: ['tenant_id', 'client_id'],
				required: ['tenant_id', 'client_id'],
				federation: { kind: 'cloud-sts', cloud: 'azure' }
			},
			{
				id: 'secret',
				fields: ['tenant_id', 'client_id', 'client_secret'],
				required: ['tenant_id', 'client_id', 'client_secret']
			},
			{
				id: 'connection_string',
				fields: ['connection_string', 'event_hubs'],
				required: ['connection_string', 'event_hubs']
			}
		]
	},
	postgresql: {
		spec: [
			audience,
			field('host', { required: true }),
			secret('password'),
			field('aws', { type: 'object', fields: [field('role_arn'), field('region')] })
		],
		signIn: [
			{
				id: 'aws',
				label: "Amazon RDS with Marmot's identity",
				identity: 'marmot',
				fields: ['aws'],
				required: ['aws.role_arn', 'aws.region'],
				federation: { kind: 'cloud-sts', cloud: 'aws' }
			},
			{ id: 'password', label: 'Password', fields: ['password'] }
		]
	},
	kubernetes: {
		spec: [field('host'), secret('token'), field('kubeconfig_path'), audience],
		signIn: [
			{
				id: 'marmot',
				identity: 'marmot',
				fields: ['host'],
				required: ['host'],
				federation: { kind: 'bearer' },
				recommended: 2
			},
			{ id: 'in-cluster', identity: 'kubernetes', recommended: 1 },
			{ id: 'token', fields: ['host', 'token'], required: ['host', 'token'] },
			{ id: 'kubeconfig', fields: ['kubeconfig_path'], required: ['kubeconfig_path'] }
		]
	},
	keycloak: {
		spec: [field('client_id'), secret('client_secret'), field('username'), secret('password')],
		signIn: [
			{ id: 'password', fields: ['username', 'password'], required: ['username', 'password'] },
			{
				id: 'client',
				fields: ['client_id', 'client_secret'],
				required: ['client_id', 'client_secret'],
				recommended: 1
			}
		]
	}
};

const setUp = (name: string) => {
	const { spec, signIn } = plugins[name];
	return { spec, ways: waysToSignIn(signIn, spec) };
};
const offers = (name: string, held: string[], config: ConfigObject = {}, current = '') => {
	const { spec, ways } = setUp(name);
	return offeredWays(ways, spec, config, held, current);
};
const ids = (methods: SignInMethod[]) => methods.map((method) => method.id);
const used = (name: string, config: ConfigObject, held = ['marmot']) => {
	const { spec, ways } = setUp(name);
	const usable = ways.all.filter((method) => applies(method, spec, config));
	return wayInUse(usable, spec, config, held, true)?.id;
};
const start = (name: string, held: string[]) => firstWay(offers(name, held))?.id;

test('the way a source starts with is offered first, and Marmot’s identity only where the server has it', () => {
	assert.deepEqual(ids(offers('grafana', ['marmot'])), ['marmot', 'token', 'token_file']);
	assert.deepEqual(ids(offers('grafana', [])), ['token', 'token_file']);
	assert.deepEqual(ids(offers('kubernetes', ['kubernetes'])), [
		'in-cluster',
		'token',
		'kubeconfig'
	]);
});

test('the form people know stays, with other ways folded, where only Marmot’s identity is offered beside it', () => {
	assert.deepEqual(ids(offers('postgresql', ['marmot'])), ['password', 'aws']);
	assert.equal(foldsOthers(offers('postgresql', ['marmot'])), true);
	assert.equal(foldsOthers(offers('s3', ['marmot'])), true);
	assert.equal(foldsOthers(offers('postgresql', ['marmot'], {}, AS_SAVED)), true);
	assert.equal(foldsOthers(offers('grafana', ['marmot'])), false);
	assert.equal(foldsOthers(offers('keycloak', [])), false);
	assert.equal(foldsOthers([]), false);
});

test('credentials a plugin takes but declares no way for stay within reach', () => {
	assert.deepEqual(ids(offers('s3', ['marmot'])), [OTHER, 'marmot']);
	assert.deepEqual(ids(offers('s3', [])), [], 'without an issuer there is nothing to choose');
	assert.deepEqual(setUp('s3').ways.all[1].fields, [
		'credentials.use_default',
		'credentials.id',
		'credentials.secret',
		'credentials.region'
	]);
});

test('a plugin without ways of its own offers none', () => {
	assert.deepEqual(waysToSignIn(undefined, plugins.s3.spec).all, []);
});

test('a role on AWS is offered only for a catalog on AWS', () => {
	assert.deepEqual(ids(offers('iceberg', ['marmot'], { catalog_type: 'rest' })), []);
	assert.deepEqual(ids(offers('iceberg', ['marmot'], { catalog_type: 'glue' })), [OTHER, 'marmot']);
});

test('a source starts with the plugin’s choice, then with Marmot’s identity where it is general', () => {
	assert.equal(start('grafana', ['marmot']), 'marmot');
	assert.equal(start('grafana', []), 'token');
	assert.equal(start('postgresql', ['marmot']), 'password');
	assert.equal(start('s3', ['marmot']), OTHER);
	assert.equal(start('kubernetes', ['marmot', 'kubernetes']), 'in-cluster');
	assert.equal(start('kubernetes', ['marmot']), 'marmot');
	assert.equal(start('keycloak', []), 'client');
});

test('a saved source opens on the way it uses', () => {
	const cases: [string, ConfigObject, string | undefined][] = [
		['grafana', { host: 'h', audience: 'https://h' }, 'marmot'],
		['grafana', { host: 'h', api_key: '********' }, 'token'],
		['grafana', { host: 'h', token_file: '/t' }, 'token_file'],
		['grafana', { host: 'h' }, undefined],
		['s3', {}, OTHER],
		['s3', { credentials: { use_default: true, region: 'eu-west-1' } }, OTHER],
		['s3', { credentials: { id: 'a', secret: '********', region: 'r' } }, OTHER],
		['s3', { credentials: { role_arn: 'arn', region: 'r', use_default: true } }, 'marmot'],
		['eventhubs', { tenant_id: 't', client_id: 'c', client_secret: '********' }, 'secret'],
		['eventhubs', { tenant_id: 't', client_id: 'c' }, 'marmot'],
		['eventhubs', { connection_string: '********', event_hubs: ['a'] }, 'connection_string'],
		['postgresql', { password: '********', aws: {} }, 'password'],
		['postgresql', { aws: { role_arn: 'a', region: 'r' } }, 'aws'],
		['postgresql', { host: 'h' }, 'password'],
		['kubernetes', { host: 'h', token: '********' }, 'token'],
		['kubernetes', { host: 'h', audience: 'h' }, 'marmot'],
		['kubernetes', {}, undefined],
		// What belongs to two ways fits none
		['kubernetes', { kubeconfig_path: '/k', host: 'h', token: '********' }, undefined],
		['grafana', { host: 'h', api_key: '********', token_file: '/t' }, undefined],
		['grafana', { host: 'h', audience: 'h', api_key: '********' }, undefined],
		['postgresql', { password: '********', aws: { role_arn: 'a', region: 'r' } }, undefined]
	];
	for (const [name, config, way] of cases)
		assert.equal(used(name, config), way, `${name} ${JSON.stringify(config)}`);
	assert.equal(used('kubernetes', {}, ['kubernetes']), 'in-cluster');
});

test('a source keeps Marmot’s identity on a server that lost it, and one that fits no way shows everything', () => {
	assert.deepEqual(ids(offers('grafana', [], {}, 'marmot')), ['marmot', 'token', 'token_file']);
	assert.equal(offers('grafana', [], {}, AS_SAVED).at(-1)?.id, AS_SAVED);
});

test('switching leaves nothing of the other ways, and switching back fills it in again', () => {
	const { spec, ways } = setUp('eventhubs');
	const config: ConfigObject = initializeConfigDefaults(spec);
	const aside = new Map<string, ConfigValue>();
	const pick = (id: string) =>
		switchTo(
			ways.all.find((w) => w.id === id)!,
			ways,
			config,
			aside
		);
	pick('secret');
	Object.assign(config, { tenant_id: 't', client_id: 'c', client_secret: 's' });
	pick('marmot');
	const empty = { event_hubs: [] };
	assert.deepEqual(config, { ...empty, tenant_id: 't', client_id: 'c', audience: 'marmot' });
	pick('connection_string');
	assert.deepEqual(config, empty);
	pick('secret');
	assert.deepEqual(config, { ...empty, tenant_id: 't', client_id: 'c', client_secret: 's' });
});

test('switching an edited source sends none of what the other way held', () => {
	const { spec, ways } = setUp('s3');
	const saved = { credentials: { use_default: false, id: 'a', secret: '********', region: 'r' } };
	const { config, ...before } = openConfig(saved, spec);
	assert.deepEqual(configToSave(config, before, [], spec), saved);

	const aside = new Map<string, ConfigValue>();
	const touched = switchTo(ways.all[0], ways, config, aside);
	(config.credentials as ConfigObject).role_arn = 'arn';
	touched.push('credentials.role_arn');
	assert.deepEqual(configToSave(config, before, touched, spec), {
		credentials: { region: 'r', role_arn: 'arn' },
		audience: 'marmot'
	});
	assert.equal(missingFor(ways.all[0], config), undefined);

	touched.push(...switchTo(ways.all[1], ways, config, aside));
	assert.deepEqual(configToSave(config, before, touched, spec), saved);
});

test('a connection made by a click stands in for the token, and goes with it', () => {
	const spec = [secret('connection', { hidden: true }), secret('token'), audience];
	const ways = waysToSignIn(
		[
			{ id: 'marmot', identity: 'marmot', federation: { kind: 'bearer' } },
			{ id: 'token', fields: ['token'], required: ['token'] }
		],
		spec
	);
	const config: ConfigObject = { connection: 'c' };
	assert.equal(missingFor(ways.all[1], config), undefined);
	assert.equal(missingFor(ways.all[1], {}), 'token');
	assert.equal(wayInUse(ways.all, spec, config, ['marmot'], true)?.id, 'token');
	switchTo(ways.all[0], ways, config, new Map());
	assert.deepEqual(config, { audience: 'marmot' });
});

test('a way’s settings that a condition hides are not sent', () => {
	const { spec } = setUp('iceberg');
	const config = { catalog_type: 'rest', credentials: { role_arn: 'arn' } };
	assert.deepEqual(cleanConfigForSubmit(config, spec), { catalog_type: 'rest' });
});

test('a value cannot end the string or the command it stands in', () => {
	const named = (name: string) => ({
		issuer: 'https://m.example.com',
		jwks_uri: '',
		subject: `pipeline:${name}`,
		audience: 'a'
	});
	const fill = (text: string, name: string, language: string, config: ConfigObject = {}) =>
		fillTrust(text, named(name), config, language);
	for (const name of ['a "b"', 'back\\slash', 'a # b; $x %(y)s `z`', "it's"]) {
		const ini = fill('claims = {"sub": "{{subject}}"}', name, 'ini');
		assert.deepEqual(JSON.parse(ini.slice('claims = '.length)), { sub: `pipeline:${name}` });
		assert.doesNotMatch(ini, /[#;$%`]/, 'nothing an ini file reads for itself');
		assert.deepEqual(JSON.parse(fill('{"sub": "{{subject}}"}', name, 'json')), {
			sub: `pipeline:${name}`
		});
		for (const text of [
			'printf %s {{subject}}',
			'printf %s "{{subject}}"',
			"printf %s '{{subject}}'"
		])
			assert.equal(
				execFileSync('sh', ['-c', fill(text, name, 'sh')], { encoding: 'utf8' }),
				`pipeline:${name}`
			);
		const json = execFileSync(
			'sh',
			['-c', fill(`printf %s '{"sub": "{{subject}}"}'`, name, 'sh')],
			{ encoding: 'utf8' }
		);
		assert.deepEqual(JSON.parse(json), { sub: `pipeline:${name}` });
	}
	assert.equal(
		fill('--sub={{subject}} {{issuer}}', 'plain', 'sh'),
		'--sub=pipeline:plain https://m.example.com'
	);
	assert.equal(fill('url: {{issuer}}', 'x', 'yaml'), 'url: https://m.example.com');
	assert.equal(
		fill('sub: {{subject}}', 'a "b" # c', 'yaml'),
		String.raw`sub: "pipeline:a \"b\" # c"`
	);
	const user = { config: { user: `O'Brien "x"` } };
	assert.equal(
		fill("CREATE USER {{config.user}}; SELECT f('{{config.user}}');", 'x', 'sql', user.config),
		`CREATE USER "O'Brien ""x"""; SELECT f('O''Brien "x"');`
	);
	assert.equal(
		fill('CREATE USER {{config.user}};', 'x', 'sql', { user: 'marmot' }),
		'CREATE USER marmot;'
	);
	assert.equal(fill('"{{config.user}}"', 'x', 'json'), '"<user>"');
});

test('keys hidden by the server’s own credentials are not sent, unless they were saved like that', () => {
	const { spec } = plugins.s3;
	const typed = { credentials: { use_default: true, id: 'a', secret: 's', region: 'r' } };
	assert.deepEqual(configToCreate(typed, spec), {
		credentials: { use_default: true, region: 'r' }
	});
	const off = { credentials: { ...typed.credentials, use_default: false } };
	assert.deepEqual(configToCreate(off, spec), off);

	const { config, ...before } = openConfig(off, spec);
	(config.credentials as ConfigObject).use_default = true;
	assert.deepEqual(configToSave(config, before, ['credentials.use_default'], spec), {
		credentials: { use_default: true, region: 'r' }
	});
	const kept = openConfig(typed, spec);
	assert.deepEqual(configToSave(kept.config, kept, [], spec), typed);
	(kept.config.credentials as ConfigObject).region = 'x';
	assert.deepEqual(configToSave(kept.config, kept, ['credentials.region'], spec), {
		credentials: { ...typed.credentials, region: 'x' }
	});
});

test('the role to assume next is shown and sent with the server’s own credentials too', () => {
	const { spec } = plugins.s3;
	const then_assume = { role_arn: 'arn', external_id: 'x' };
	const own = { use_default: true, region: 'r', then_assume };
	const hidden = spec[0].fields?.filter((f) => shouldHideField(f, own)).map((f) => f.name);
	assert.deepEqual(hidden, ['id', 'secret', 'role_arn', 'region', 'endpoint']);
	assert.deepEqual(configToCreate({ credentials: { ...own, id: 'a' } }, spec), {
		credentials: own
	});

	const switched = ['credentials.use_default'];
	const { config, ...before } = openConfig({ credentials: own }, spec);
	assert.deepEqual(configToSave(config, before, switched, spec), { credentials: own });
	// The deprecated names of the same role are not shown, and go back as they were saved
	const old = { use_default: true, role: 'arn', role_external_id: 'x' };
	const { config: again, ...then } = openConfig({ credentials: old }, spec);
	assert.deepEqual(configToSave(again, then, switched, spec), { credentials: old });
});

test('a saved source without any setting to sign in is told from one that fits several ways', () => {
	const any = (name: string, config: ConfigObject) => {
		const { spec, ways } = setUp(name);
		return anySet(ways, spec, config);
	};
	assert.equal(any('grafana', { host: 'h' }), false);
	assert.equal(any('kubernetes', {}), false);
	assert.equal(any('s3', { credentials: { use_default: true, region: 'r' } }), false);
	assert.equal(any('grafana', { host: 'h', api_key: '********', token_file: '/t' }), true);
	assert.equal(any('grafana', { host: 'h', audience: 'h' }), true);
});

test('trust steps are filled in, and what is not known yet stays to be seen', () => {
	const identity = {
		issuer: 'https://marmot.example.com',
		jwks_uri: 'https://marmot.example.com/.well-known/jwks.json',
		subject: 'pipeline:sales'
	};
	assert.equal(
		fillTrust('{{issuer_host}} {{subject}} {{audience}} {{config.aws.role_arn}}', identity, {
			aws: { role_arn: 'arn' }
		}),
		'marmot.example.com pipeline:sales <audience> arn'
	);
	assert.equal(fillTrust('{{jwks_uri}} {{config.aws.region}}', null, {}), '<jwks-uri> <region>');
});
