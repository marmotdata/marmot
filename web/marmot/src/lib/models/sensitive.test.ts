import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ModelConnection, SensitiveDataState } from './api.ts';
import { awaitsChoice, changedRule, lacksLocation, permits, stopsAt } from './sensitive.ts';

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
		(['local', 'private', 'external', undefined] as const).map((location) =>
			permits(allowed, { location })
		);
	assert.deepEqual(may('local_private'), [true, true, false, false]);
	assert.deepEqual(may('per_model'), [true, true, false, false]);
	assert.deepEqual(may('local'), [true, false, false, false]);
	assert.deepEqual(may('any'), [true, true, true, true]);
});

test('the stricter of the rule and the choice for the model wins', () => {
	const may = (private_data: 'allowed' | 'withheld') =>
		(['per_model', 'local_private', 'local', 'any'] as const).map((allowed) =>
			permits(allowed, { location: 'external', private_data })
		);
	assert.deepEqual(may('allowed'), [true, false, false, true]);
	assert.deepEqual(may('withheld'), [false, false, false, false]);
	assert.equal(permits('any', { location: 'local', private_data: 'withheld' }), false);
	assert.equal(permits('local', { location: 'local', private_data: 'allowed' }), true);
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

test('the model in use is named when it may not have the data and nothing takes over', () => {
	const all = models as ModelConnection[];
	const alone = { ...rule, continue_on: '' };
	assert.equal(stopsAt(alone, all, 'unset')?.id, 'unset');
	assert.equal(stopsAt(alone, all, 'p'), undefined);
	assert.equal(stopsAt({ ...alone, allowed: 'local' }, all, 'p')?.id, 'p');
	assert.equal(stopsAt({ ...alone, allowed: 'any' }, all, 'unset'), undefined);
	assert.equal(stopsAt(alone, all, undefined), undefined);
	// Somebody chose that for it, so it is no news, but it takes over from nobody
	const kept = all.map((c) => ({ ...c, private_data: 'withheld' as const }));
	assert.equal(stopsAt(alone, kept, 'unset'), undefined);
	assert.equal(stopsAt(rule, [all[2], kept[1]], 'unset')?.id, 'unset');
	// One that takes over has to be allowed to, and still connected
	assert.equal(stopsAt(rule, all, 'unset'), undefined);
	assert.equal(stopsAt({ ...rule, allowed: 'local' }, all, 'unset')?.id, 'unset');
	assert.equal(stopsAt({ ...rule, continue_on: 'gone' }, all, 'unset')?.id, 'unset');
});

test('a model without a location is placed here, or in the configuration it comes from', () => {
	const model = { id: 'a', location: '', read_only: false } as unknown as ModelConnection;
	const set = { ...model, read_only: true };
	assert.equal(lacksLocation(model, true), 'here');
	assert.equal(lacksLocation(model, false), undefined);
	assert.equal(lacksLocation(set, true), 'configuration');
	assert.equal(lacksLocation({ ...set, location: 'external' }, true), undefined);
	assert.equal(lacksLocation({ ...model, private_data: 'withheld' }, true), undefined);
	assert.equal(lacksLocation(undefined, true), undefined);
});
