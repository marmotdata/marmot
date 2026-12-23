import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { SensitiveDataState } from './api.ts';
import { awaitsChoice, changedRule, permits } from './sensitive.ts';

const rule: SensitiveDataState = {
	allowed: 'local_private',
	untraced: 'sensitive',
	continue_on: 'p',
	chosen: true
};
const models = [
	{ id: 'l', location: 'local' as const },
	{ id: 'p', location: 'private' as const },
	{ id: 'unset' }
];

test('a location nobody declared counts as external', () => {
	const may = (allowed: SensitiveDataState['allowed']) =>
		(['local', 'private', 'external', undefined] as const).map((l) => permits(allowed, l));
	assert.deepEqual(may('local_private'), [true, true, false, false]);
	assert.deepEqual(may('local'), [true, false, false, false]);
	assert.deepEqual(may('any'), [true, true, true, true]);
});

test('one change sends the rest as it was', () => {
	assert.deepEqual(changedRule(rule, { untraced: 'allowed' }, models), {
		allowed: 'local_private',
		untraced: 'allowed',
		continue_on: 'p'
	});
});

test('a model the change rules out, or that is gone, is taken off', () => {
	assert.equal(changedRule(rule, { allowed: 'local' }, models).continue_on, '');
	const gone = { ...rule, continue_on: 'gone', continue_on_removed: true };
	assert.equal(changedRule(gone, { untraced: 'allowed' }, models).continue_on, '');
	assert.equal(changedRule(gone, { continue_on: 'l' }, models).continue_on, 'l');
});

test('what the configuration sets is sent unchanged', () => {
	const fixed = { ...rule, continue_on_from_config: true };
	assert.equal(changedRule(fixed, { allowed: 'local' }, models).continue_on, 'p');
});

test('only a rule an upgrade left open waits for a choice', () => {
	assert.equal(awaitsChoice({ ...rule, allowed: 'any', chosen: false }), true);
	assert.equal(awaitsChoice({ ...rule, allowed: 'any' }), false);
	assert.equal(awaitsChoice({ ...rule, chosen: false }), false);
});
