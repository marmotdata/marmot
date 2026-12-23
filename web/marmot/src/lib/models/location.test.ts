import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { LocationReason, LocationSuggestion } from './api.ts';
import { locationHelp, modelAndLocation } from './location.ts';

const suggest = (
	location_suggested: 'local' | 'external',
	location_reason_code: string,
	location_reason = 'the words of the server'
): LocationSuggestion => ({
	location_suggested,
	location_reason,
	location_reason_code: location_reason_code as LocationReason
});

test('a suggestion comes with its reason', () => {
	const local = locationHelp('', suggest('local', 'this_machine'), false);
	assert.match(local, /Looks local: the address is this machine\./);
	const hosted = locationHelp('', suggest('external', 'not_your_network'), true);
	assert.match(hosted, /Looks external: the address is not on your own network\./);
});

test('a reason this page does not know is given in the words of the server', () => {
	assert.match(locationHelp('', suggest('external', 'new_one'), false), /the words of the server/);
});

test('without a suggestion nothing is guessed', () => {
	assert.doesNotMatch(locationHelp('', null, false), /looks/i);
});

test('what someone declared is not argued with, except that local is easily wrong', () => {
	const other = suggest('external', 'hosted_behind_local');
	assert.doesNotMatch(locationHelp('private', other, false), /looks/i);
	for (const s of [other, suggest('local', 'this_machine'), null])
		assert.match(
			locationHelp('local', s, false),
			/hardware you control\. Some local servers pass requests on\./
		);
	assert.match(locationHelp('local', other, true), /address or model changed/);
});

test('a model is named with where it runs only once that is declared', () => {
	assert.equal(modelAndLocation({ model: 'qwen3', location: 'local' }), 'qwen3 · Local');
	assert.equal(modelAndLocation({ model: 'qwen3' }), 'qwen3');
});
