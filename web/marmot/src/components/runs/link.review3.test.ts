import assert from 'node:assert/strict';
import { test } from 'node:test';
import { sentFrom } from './link.ts';
import type { ConfigField } from './pipeline.ts';

// MongoDB's connection URI goes before every other setting, the switch for TLS too, so only the URI says whether it is encrypted
test('a MongoDB connection URI is encrypted by what stands in it and not by the switch beside it', () => {
	const field = (name: string, more = {}) =>
		({ name, type: 'string', label: name, ...more }) as ConfigField;
	const spec = [
		field('connection_uri'),
		field('host'),
		field('password', { type: 'password', sensitive: true }),
		field('tls', { type: 'bool', default: true })
	];
	for (const [uri, tls, encrypted] of [
		['mongodb://marmot@db.internal/shop', true, false],
		['mongodb://marmot@a.internal,b.internal/shop?replicaSet=rs0&tls=false', true, false],
		['mongodb+srv://marmot@c0.kelp.net/shop?tls=false', true, false],
		['mongodb://marmot@db.internal/shop?tls=true', false, true],
		['mongodb://marmot@a.internal,b.internal/shop?ssl=true', true, true],
		['mongodb+srv://marmot@c0.kelp.net/shop', false, true]
	] as const)
		assert.equal(
			sentFrom('password', spec, { connection_uri: uri, tls }).encrypted,
			encrypted,
			uri
		);
	assert.equal(sentFrom('password', spec, { host: 'db.internal', tls: true }).encrypted, true);
});
