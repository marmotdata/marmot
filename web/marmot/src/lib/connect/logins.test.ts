import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { withoutLogins } from './logins.ts';
import { parse, pastedAfter } from './parse.ts';

// The server is held to the same file in internal/core/llm/logins_test.go
const file = new URL(
	'../../../../../internal/core/llm/testdata/pasted_logins.json',
	import.meta.url
);
const cases: { text: string; sent: string }[] = JSON.parse(readFileSync(file, 'utf8'));

test('the password of a pasted connection is taken out as the server does', () => {
	assert.ok(cases.length);
	for (const { text, sent } of cases) {
		assert.equal(withoutLogins(text), sent);
		assert.equal(withoutLogins(sent), sent);
	}
});

test('a paste that is understood is sent the same way', () => {
	for (const { text, sent } of cases) {
		const pasted = parse(text);
		if (pasted) assert.equal(pastedAfter(pasted, []).text, sent);
	}
});

test('settings with a weak password are understood', () => {
	for (const { text } of cases.filter(({ text }) =>
		/^(host=|DB_|PGHOST=|Server=|PGPASSWORD=\S+ psql )[^]*localhost/.test(text)
	))
		assert.ok(parse(text)?.config.password, text);
});
