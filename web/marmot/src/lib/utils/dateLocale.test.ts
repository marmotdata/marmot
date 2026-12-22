import assert from 'node:assert/strict';
import { test } from 'node:test';
import { formatCell } from '../assistant/querycard.ts';
import { regionalLocale } from './dateLocale.ts';

test('dates use the form of the UI language the browser asks for', () => {
	const cases: [string, string[], string][] = [
		['en', ['en-GB', 'en-US', 'en'], 'en-GB'],
		['en', ['fr-FR', 'en-AU'], 'en-AU'],
		['en', ['en-US', 'en'], 'en-US'],
		['en', ['de-DE'], 'en'],
		['en', [], 'en'],
		['es', ['en-GB', 'es-MX'], 'es-MX'],
		['es', ['est-EE'], 'es']
	];
	for (const [ui, preferred, want] of cases) assert.equal(regionalLocale(ui, preferred), want);
});

test('a date cell follows the date locale and leaves numbers to the UI language', () => {
	assert.equal(
		formatCell('2026-12-22', 'en', { format: 'date', dateLocale: 'en-GB' }),
		'22 Dec 2026'
	);
	assert.equal(
		formatCell('12', 'en', { format: 'currency', unit: 'USD', dateLocale: 'en-GB' }),
		'$12.00'
	);
});
