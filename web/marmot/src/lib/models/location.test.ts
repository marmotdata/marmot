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

test('a suggestion comes with its reason and the doubt about it', () => {
	const local = locationHelp('', suggest('local', 'this_machine'), false);
	assert.match(local, /looks local: the address is this machine\./);
	assert.match(local, /pass requests on to a hosted model/);
	const hosted = locationHelp('', suggest('external', 'not_your_network'), true);
	assert.match(hosted, /looks external: the address is not on your own network\./);
});

test('a reason this page does not know is given in the words of the server', () => {
	assert.match(locationHelp('', suggest('external', 'new_one'), false), /the words of the server/);
});

test('without a suggestion nothing is guessed', () => {
	assert.doesNotMatch(locationHelp('', null, false), /looks/);
});

test('what someone declared is not argued with, except that local is easily wrong', () => {
	const other = suggest('external', 'hosted_behind_local');
	assert.doesNotMatch(locationHelp('private', other, false), /looks/);
	assert.match(locationHelp('local', other, false), /hardware you control/);
	assert.match(locationHelp('local', other, true), /has changed/);
});

test('a model is named with where it runs only once that is declared', () => {
	assert.equal(modelAndLocation({ model: 'qwen3', location: 'local' }), 'qwen3 · Local');
	assert.equal(modelAndLocation({ model: 'qwen3' }), 'qwen3');
});
