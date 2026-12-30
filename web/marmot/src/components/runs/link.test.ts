import assert from 'node:assert/strict';
import { test } from 'node:test';
import { addressIn, freeName, readLink, sentFrom, settingsIn } from './link.ts';
import type { ConfigField } from './pipeline.ts';

const field = (name: string, over: Partial<ConfigField> = {}): ConfigField => ({
	name,
	type: 'string',
	label: name,
	description: '',
	required: false,
	sensitive: false,
	...over
});
const spec = [
	field('host'),
	field('port', { type: 'int' }),
	field('user'),
	field('database'),
	field('url'),
	field('bootstrap_servers'),
	field('hosts', { type: 'multiselect' }),
	field('repositories', { type: 'multiselect' }),
	field('password', { type: 'password', sensitive: true }),
	field('username', { sensitive: true }),
	field('uri', { hidden: true }),
	field('endpoint', { group: 'Advanced' }),
	field('token_file'),
	field('api_token'),
	field('path'),
	field('cloud_id'),
	field('role_arn'),
	field('certificate_fingerprint'),
	field('protocol', { type: 'select', options: [{ label: 'HTTP', value: 'http' }] }),
	field('verify_ssl', { type: 'bool' }),
	field('credentials', { type: 'object' }),
	field('tags', { type: 'multiselect' }),
	field('schema_registry', {
		type: 'object',
		fields: [field('url'), field('config', { type: 'object', fields: [field('password')] })]
	}),
	field('authentication', { type: 'object', fields: [field('password')] })
];
const read = (query: string) => readLink(new URLSearchParams(query), spec);

test('a link fills in the address, the user, the name and the schedule', () => {
	const link = read(
		'plugin=postgresql&name=shop&schedule=daily&set.host=db.internal&set.port=5433&set.user=me&set.repositories=a&set.repositories=b/c'
	);
	assert.deepEqual(link, {
		name: 'shop',
		cron: '0 2 * * *',
		config: {
			host: 'db.internal',
			port: 5433,
			user: 'me',
			repositories: ['a', 'b/c']
		},
		filled: ['host', 'port', 'user', 'repositories']
	});
});

test('a link never fills in a secret, what points at one, or how safe the connection is', () => {
	for (const name of [
		'password',
		'username',
		'uri',
		'endpoint',
		'token_file',
		'api_token',
		'path',
		'cloud_id',
		'role_arn',
		'certificate_fingerprint',
		'protocol',
		'verify_ssl',
		'credentials',
		'credentials.secret',
		'tags',
		'unknown',
		'__proto__'
	]) {
		const link = read(`set.${name}=x`);
		assert.deepEqual(link.config, {}, name);
	}
});

test('a value that is not what the setting takes is left out', () => {
	for (const query of [
		'set.port=abc',
		'set.port=-1',
		'set.host=',
		'set.host=a&set.host=b',
		`set.host=${'a'.repeat(300)}`,
		`set.host=${encodeURIComponent('db.internal\nevil.example')}`,
		`set.host=${encodeURIComponent('db.internal\u202egro.live')}`,
		`set.host=${encodeURIComponent('postgres://me:pw@db.internal')}`,
		`set.repositories=${encodeURIComponent('https://me:pw@git.example/a')}`
	])
		assert.deepEqual(read(query).config, {}, query);
	assert.equal(read('name=a%20b').name, undefined);
	assert.equal(read('schedule=* * * * *').cron, undefined);
	assert.equal(read('schedule=constructor').cron, undefined);
});

test('no value holds what would begin another part of a connection string', () => {
	for (const [name, value] of [
		['database', 'shop@tcp(evil.example:3306)/shop?allowCleartextPasswords=true&a='],
		['user', 'reader:x@evil.example:19017/?tlsInsecure=true&appName='],
		['user', 'reader@evil.example'],
		['database', 'shop?host=evil.example'],
		['database', 'shop;Server=evil.example'],
		['database', 'shop host=evil.example'],
		['database', "shop' host='evil.example"],
		['database', '../shop'],
		['user', 'a%40evil.example'],
		['host', 'db.internal)/x?a=b'],
		['host', 'db.internal/shop'],
		['host', 'db.internal@evil.example'],
		['host', 'db.internal#evil.example'],
		['host', 'db.internal\\evil.example'],
		['host', 'db.internal evil.example'],
		['url', 'https://db.internal@evil.example'],
		['url', 'https://db.internal?next=evil.example'],
		['url', 'javascript:alert(1)'],
		['host', 'localhost://nats.internal.example/'],
		['url', 'evil.example://db.internal'],
		['url', 'bolt+ssc://db.internal'],
		['url', 'neo4j+ssc://db.internal'],
		['bootstrap_servers', 'a:9092,b@evil.example:9092'],
		['repositories', '../../evil']
	])
		assert.deepEqual(read(`set.${name}=${encodeURIComponent(value)}`).config, {}, value);
	const many = Array.from({ length: 21 }, (_, n) => `set.hosts=h${n}`).join('&');
	assert.deepEqual(read(many).config, {});
	for (const [name, value] of [
		['host', '10.0.0.4'],
		['host', '[fd00::1]'],
		['host', 'tcp://docker-proxy:2375'],
		['url', 'https://bi.example.com:8443/api/v1'],
		['bootstrap_servers', 'a.internal:9092,b.internal:9092'],
		['database', 'shop_eu-1.x']
	])
		assert.deepEqual(read(`set.${name}=${encodeURIComponent(value)}`).config, { [name]: value });
});

test('only plain letters are filled in, as others can look like them or like nothing', () => {
	for (const [name, value] of [
		['host', '\u0430pple.example'],
		['host', 'b\u00fccher.example'],
		['host', 'db\u3164.example'],
		['host', '\u017fhop.example'],
		['host', '\u212Aelp.example'],
		['url', 'https://\u0430pple.example'],
		['user', 'm\u0435'],
		['repositories', '\u0430cme/shop']
	])
		assert.deepEqual(read(`set.${name}=${encodeURIComponent(value)}`).config, {}, value);
	assert.deepEqual(read('set.host=xn--pple-43d.example').config, { host: 'xn--pple-43d.example' });
});

test('every setting a link names is taken out of the address bar', () => {
	const params = new URLSearchParams('plugin=x&set.host=a&SET.password=b&set.host=c&name=d');
	assert.deepEqual(settingsIn(params), ['set.host', 'SET.password']);
});

test('every address a link can fill in stands beside the secrets', () => {
	for (const name of [
		'host',
		'url',
		'bootstrap_servers',
		'org_url',
		'base_url',
		'server_url',
		'host_port',
		'tracking_uri',
		'instance_url',
		'connection_string'
	]) {
		const link = readLink(new URLSearchParams(`set.${name}=x.example`), [field(name)]);
		assert.equal(addressIn(link.config), 'x.example', name);
	}
	const config = {
		bootstrap_servers: 'k:9092',
		schema_registry: { url: 'https://r.example', config: {} },
		authentication: {}
	};
	assert.equal(sentFrom('authentication.password', spec, config).address, 'k:9092');
	assert.equal(
		sentFrom('schema_registry.config.password', spec, config).address,
		'https://r.example'
	);
	assert.equal(
		sentFrom('schema_registry.config.password', spec, { ...config, schema_registry: {} }).address,
		''
	);
});

test('the address is the whole one, the way it is looked up', () => {
	assert.equal(addressIn({ host: 'db.internal', port: 5432 }), 'db.internal:5432');
	assert.equal(addressIn({ host: 'db.internal:6000', port: 5432 }), 'db.internal:6000');
	assert.equal(addressIn({ url: 'https://broker.example/api' }), 'https://broker.example/api');
	assert.equal(addressIn({ addresses: ['https://a', 'https://b'] }), 'https://a, https://b');
	assert.equal(addressIn({ account: 'acme-eu', user: 'me' }), 'acme-eu');
	assert.equal(addressIn({ owner: 'acme' }), '');
	assert.equal(addressIn({ host: 'аpple.example' }), 'xn--pple-43d.example');
});

test('an address with a login inside is shown without it', () => {
	assert.equal(
		addressIn({ connection_uri: 'mongodb+srv://me:Kestrel77@c0.kelp.net/shop' }),
		'mongodb+srv://c0.kelp.net/shop'
	);
	assert.equal(addressIn({ url: 'https://me:p@ss@kelp.net' }), 'https://kelp.net');
});

test('a name nobody uses yet', () => {
	assert.equal(freeName('postgresql', []), 'postgresql');
	assert.equal(freeName('postgresql', ['PostgreSQL', 'postgresql-2']), 'postgresql-3');
	assert.equal(freeName('kelp/warehouse', []), 'warehouse');
});

test('a plain name fills in the setting that the plugin calls something else', () => {
	const at = (query: string, ...names: string[]) =>
		readLink(
			new URLSearchParams(query),
			names.map((n) => field(n, n === 'db' ? { type: 'int' } : {}))
		).config;
	assert.deepEqual(at('set.user=reader', 'username'), { username: 'reader' });
	assert.deepEqual(at('set.database=shop', 'query_database'), { query_database: 'shop' });
	assert.deepEqual(at('set.database=2', 'db'), { db: 2 });
	assert.deepEqual(at('set.database=shop', 'db'), {});
	assert.deepEqual(at('set.account=acme', 'owner'), { owner: 'acme' });
	// Its own name goes first, both in the plugin and in the link
	assert.deepEqual(at('set.database=shop', 'database', 'query_database'), { database: 'shop' });
	assert.deepEqual(at('set.user=a&set.username=b', 'username'), { username: 'b' });
	assert.deepEqual(
		readLink(new URLSearchParams('set.user=reader'), [field('username', { sensitive: true })])
			.config,
		{}
	);
});

test('a link makes a connection stricter and never weaker', () => {
	const options = (...values: string[]) => values.map((value) => ({ label: value, value }));
	const pg = options('disable', 'require', 'verify-ca', 'verify-full');
	const my = options('false', 'true', 'skip-verify', 'preferred');
	const inGroup = { group: 'Authentication' };
	const read = (f: ConfigField, value: string) =>
		readLink(new URLSearchParams([[`set.${f.name}`, value]]), [f]).config[f.name];
	for (const [name, over, value, filled] of [
		['ssl_mode', { default: 'disable', options: pg }, 'verify-full', 'verify-full'],
		['ssl_mode', { options: pg }, 'require', 'require'],
		['ssl_mode', { default: 'require', options: pg }, 'verify-ca', 'verify-ca'],
		['ssl_mode', { default: 'require', options: pg }, 'disable', undefined],
		['ssl_mode', { default: 'verify-full', options: pg }, 'require', undefined],
		['ssl_mode', { default: 'require', options: pg }, 'require', undefined],
		['ssl_mode', { default: 'something', options: pg }, 'require', undefined],
		['ssl_mode', { default: 'disable', options: pg }, 'preferred', undefined],
		['tls', { default: 'false', options: my }, 'skip-verify', 'skip-verify'],
		['tls', { default: 'true', options: my }, 'skip-verify', undefined],
		['tls', { type: 'bool', default: false }, 'true', true],
		['tls', { type: 'bool', default: true }, 'false', undefined],
		['tls', { type: 'bool', default: 'true' }, 'true', undefined],
		['tls', { type: 'object' }, 'true', undefined],
		['tls_insecure', { type: 'bool' }, 'true', undefined],
		['tls', { type: 'bool', hidden: true }, 'true', undefined]
	] as [string, Partial<ConfigField>, string, unknown][])
		assert.equal(read(field(name, { ...inGroup, ...over }), value), filled, `${name}=${value}`);
});

test('beside a secret stands where it goes and whether it is encrypted, as the form has it now', () => {
	const choice = (name: string, ...values: string[]) => ({
		...field(name, { type: 'select' }),
		options: values.map((value) => ({ value, label: value }))
	});
	const [host, url, password] = [
		field('host'),
		field('url'),
		field('password', { type: 'password' })
	];
	const ssl = choice('ssl_mode', 'disable', 'require', 'verify-full');
	const tls = choice('tls', 'false', 'true', 'skip-verify', 'preferred');
	const group = {
		...field('tls', { type: 'object' }),
		fields: [field('enabled', { type: 'bool' })]
	};
	const db = { host: 'db.internal', port: 5432 };
	const at = 'db.internal:5432';
	for (const [fields, config, address, encrypted] of [
		[[host, ssl], { ...db, ssl_mode: 'disable' }, at, false],
		[[host, ssl], { ...db, ssl_mode: 'require' }, at, true],
		[[host, tls], { ...db, tls: 'skip-verify' }, at, true],
		[[host, tls], { ...db, tls: 'preferred' }, at, undefined],
		[[host, field('secure', { type: 'bool' })], { ...db, secure: true }, at, true],
		[[host, field('secure', { type: 'bool' })], { ...db, secure: false }, at, false],
		[[host, group], { ...db, tls: { enabled: true } }, at, true],
		[[host, group], db, at, false],
		[[host], db, at, undefined],
		[[host, ssl], { port: 5432, ssl_mode: 'require' }, '', undefined],
		[[url], { url: 'https://bi.example' }, 'https://bi.example', true],
		[[url], { url: 'http://bi.example' }, 'http://bi.example', false],
		[
			[url],
			{ url: 'https://a.example,http://b.example' },
			'https://a.example,http://b.example',
			false
		],
		[[url], { url: 'bolt+s://g.example' }, 'bolt+s://g.example', true],
		[[url], { url: 'bolt://g.example' }, 'bolt://g.example', false],
		[
			[url, field('encrypted', { type: 'bool' })],
			{ url: 'bolt://g.example', encrypted: true },
			'bolt://g.example',
			true
		],
		[
			[url, field('start_tls', { type: 'bool' })],
			{ url: 'ldap://d.example', start_tls: true },
			'ldap://d.example',
			true
		],
		[[host], { host: 'us' }, '', undefined],
		[
			[url],
			{
				url: 'https://bi.example',
				marmot_url: 'http://localhost:8080',
				github_hosts: ['github.com']
			},
			'https://bi.example',
			true
		]
	] as [ConfigField[], ConfigObject, string, boolean | undefined][])
		assert.deepEqual(
			sentFrom('password', [...fields, password], config),
			{ address, encrypted },
			JSON.stringify(config)
		);
});

test('an address with a secret inside is never shown, nor one beside a key that stays here', () => {
	const inside = { ...field('connection_string'), sensitive: true };
	const config = {
		connection_string: 'Endpoint=sb://x;SharedAccessKey=s3cret',
		host: 'db.internal'
	};
	assert.equal(sentFrom('password', [inside, field('host')], config).address, '');
	assert.equal(sentFrom('password', [inside, field('host')], config, true).address, '');
	for (const name of ['private_key', 'consumer_config'])
		assert.equal(sentFrom(name, [field('host')], config).address, '', name);
});

test('nothing is said of the host once a secret address is filled in, as the plugin follows that alone', () => {
	const secret = (name: string) => field(name, { type: 'password', sensitive: true });
	for (const [address, password, beside] of [
		['connection_uri', 'password', { host: 'db.internal', port: 27017, tls: true }],
		[
			'connection_string',
			'account_key',
			{ account_name: 'shop', endpoint: 'https://blob.internal' }
		]
	] as const) {
		const spec = [secret(address), secret(password), ...Object.keys(beside).map((n) => field(n))];
		for (const fromLink of [false, true]) {
			const said = (value: string) =>
				sentFrom(password, spec, { ...beside, [address]: value }, fromLink);
			assert.deepEqual(said('filled in'), { address: '' }, address);
			assert.notEqual(said('').address, '', address);
		}
	}
});

test('a secret address does not say that it goes to the host beside it', () => {
	const uri = { ...field('connection_uri'), sensitive: true };
	const spec = [uri, field('host'), { ...field('password'), sensitive: true }];
	for (const fromLink of [false, true]) {
		const config = { host: 'db.internal' };
		assert.deepEqual(sentFrom('connection_uri', spec, config, fromLink), { address: '' });
		assert.equal(sentFrom('password', spec, config, fromLink).address, 'db.internal');
	}
});

test('nothing is claimed of a switch that is off because the plugin has it off', () => {
	const tls = (over: boolean) => ({ ...field('tls'), type: 'bool', default: over });
	const told = (byDefault: boolean, value: boolean) =>
		sentFrom('api_key', [field('host_port'), tls(byDefault)], { host_port: 'a:7233', tls: value })
			.encrypted;
	assert.equal(told(false, false), undefined);
	assert.equal(told(false, true), true);
	assert.equal(told(true, false), false);
});
