import assert from 'node:assert/strict';
import { test } from 'node:test';
import { sentFrom } from './link.ts';
import type { ConfigField } from './pipeline.ts';

// The driver reads tls and ssl only behind the ? and parts its options by & and ; alike
test('only the options of a MongoDB connection URI say whether it is encrypted', () => {
	const field = (name: string, type = 'string') => ({ name, type, label: name }) as ConfigField;
	const spec = [field('connection_uri'), field('host'), field('password', 'password')];
	for (const [uri, encrypted] of [
		['mongodb://db.internal/shop&tls=true', false],
		['mongodb://marmot:x&tls=true@db.internal/shop', false],
		['mongodb://db.internal/shop?replicaSet=rs0;tls=true', true],
		['mongodb+srv://c0.example.com/shop?retryWrites=true;tls=false', false],
		['mongodb+srv://c0.example.com/shop?appName=a?b&tls=false', false],
		['mongodb+srv://marmot:x?tls=false@c0.example.com/shop', true]
	] as const)
		assert.equal(sentFrom('password', spec, { connection_uri: uri }).encrypted, encrypted, uri);
});
