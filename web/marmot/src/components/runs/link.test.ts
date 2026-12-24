import assert from 'node:assert/strict';
import { test } from 'node:test';
import { addressIn, freeName, readLink } from './link.ts';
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
	field('password', { type: 'password', sensitive: true }),
	field('repositories', { type: 'multiselect' }),
	field('protocol', { type: 'select', options: [{ label: 'HTTP', value: 'http' }] }),
	field('token_file'),
	field('api_token'),
	field('certificate_fingerprint'),
	field('verify_ssl', { type: 'bool' }),
	field('credentials', { type: 'object' }),
	field('connection', { hidden: true }),
	field('ssl_mode', { group: 'Authentication' }),
	field('filter', { type: 'object' }),
	field('tags', { type: 'multiselect' })
];
const read = (query: string) => readLink(new URLSearchParams(query), spec);

test('a link fills in the address, the user, the name and the schedule', () => {
	const link = read(
		'plugin=postgresql&name=shop&schedule=daily&set.host=db.internal&set.port=5433&set.user=me&set.repositories=a&set.repositories=b&set.protocol=http'
	);
	assert.deepEqual(link, {
		name: 'shop',
		cron: '0 2 * * *',
		config: {
			host: 'db.internal',
			port: 5433,
			user: 'me',
			repositories: ['a', 'b'],
			protocol: 'http'
		},
		filled: ['host', 'port', 'user', 'repositories', 'protocol'],
		refused: []
	});
});

test('a link never fills in a secret, what points at one, or how safe the connection is', () => {
	for (const name of [
		'password',
		'token_file',
		'api_token',
		'certificate_fingerprint',
		'verify_ssl',
		'credentials',
		'credentials.secret',
		'connection',
		'ssl_mode',
		'filter',
		'tags',
		'unknown',
		'__proto__'
	]) {
		const link = read(`set.${name}=x`);
		assert.deepEqual(link.config, {}, name);
		assert.deepEqual(link.refused, [`set.${name}`], name);
	}
});

test('a value that is not what the setting takes is left out', () => {
	for (const query of [
		'set.port=abc',
		'set.port=-1',
		'set.protocol=ftp',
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

test('the address is the whole one, the way it is looked up', () => {
	assert.equal(addressIn({ host: 'db.internal', port: 5432 }), 'db.internal:5432');
	assert.equal(addressIn({ url: 'https://broker.example/api' }), 'https://broker.example/api');
	assert.equal(addressIn({ addresses: ['https://a', 'https://b'] }), 'https://a, https://b');
	assert.equal(addressIn({ account: 'acme-eu', user: 'me' }), 'acme-eu');
	assert.equal(addressIn({ owner: 'acme' }), '');
	assert.equal(addressIn({ host: 'аpple.example' }), 'xn--pple-43d.example');
});

test('a name nobody uses yet', () => {
	assert.equal(freeName('postgresql', []), 'postgresql');
	assert.equal(freeName('postgresql', ['PostgreSQL', 'postgresql-2']), 'postgresql-3');
	assert.equal(freeName('kelp/warehouse', []), 'warehouse');
});
