import assert from 'node:assert/strict';
import { test } from 'node:test';
import { locationHelp, modelAndLocation } from './location.ts';

const saved = {
	base_url: 'http://localhost:11434/v1',
	model: 'qwen3',
	location_suggested: 'local' as const,
	location_reason: 'the address is this machine'
};
const form = { baseURL: saved.base_url, model: saved.model, location: '' as const };

test('a suggestion comes with its reason and the doubt about it', () => {
	assert.match(locationHelp(saved, form), /looks local: the address is this machine\./);
	assert.match(locationHelp(saved, form), /pass requests on to a hosted model/);
	const hosted = {
		...saved,
		location_suggested: 'external' as const,
		location_reason: 'the address is not on your own network'
	};
	assert.match(locationHelp(hosted, form), /looks external: the address is not/);
});

test('a suggestion for another address or model is not shown', () => {
	for (const edit of [{ baseURL: 'https://api.example.com/v1' }, { model: 'qwen3:cloud' }]) {
		assert.doesNotMatch(locationHelp(saved, { ...form, ...edit }), /looks/);
		assert.match(locationHelp(saved, { ...form, ...edit, location: 'local' }), /has changed/);
	}
	assert.doesNotMatch(locationHelp(null, form), /looks/);
	// Spaces around an address are taken off when it is saved
	assert.match(locationHelp(saved, { ...form, baseURL: ` ${saved.base_url} ` }), /looks local/);
});

test('what someone declared is not argued with, except that local is easily wrong', () => {
	assert.doesNotMatch(locationHelp(saved, { ...form, location: 'private' }), /looks/);
	assert.match(locationHelp(saved, { ...form, location: 'local' }), /hardware you control/);
});

test('a model is named with where it runs only once that is declared', () => {
	assert.equal(modelAndLocation({ model: 'qwen3', location: 'local' }), 'qwen3 · Local');
	assert.equal(modelAndLocation({ model: 'qwen3' }), 'qwen3');
});
