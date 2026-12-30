import assert from 'node:assert/strict';
import { test } from 'node:test';
import { pageIcon } from './buttons.ts';
import { pageContext } from './pageContext.ts';
import { addedItemIcon, addedSuggestions, extendAssistant, todaysQuestions } from './registry.ts';

const open = (routeId: string, params: Record<string, string>, address: string) =>
	pageContext(routeId, params, new URL(address, 'http://marmot.example'), 'Title');

test('nothing is added until a build adds it', async () => {
	assert.equal(open('/orders/[id]', { id: 'o1' }, '/orders/o1').kind, undefined);
	assert.equal(pageIcon('/orders/o1'), 'arrow-forward');
	assert.equal(addedItemIcon('order'), undefined);
	assert.deepEqual(await addedSuggestions({ gettingStarted: false }), []);
});

test('an added page says what it shows, and the usual ones still do', () => {
	extendAssistant({
		pages: {
			'/orders': { kind: 'orders' },
			'/orders/[id]/lines/[line]': { kind: 'order line', id: 'line' }
		},
		pageIcons: [
			['/orders/new', 'add'],
			['/orders', 'inbox'],
			['/settings/teams', 'inbox']
		],
		itemIcons: { order: 'inbox' }
	});
	assert.deepEqual(open('/orders', {}, '/orders?token=secret&tab=open'), {
		path: '/orders?tab=open',
		title: 'Title',
		kind: 'orders',
		id: undefined
	});
	const line = open('/orders/[id]/lines/[line]', { id: 'o1', line: 'l2' }, '/orders/o1/lines/l2');
	assert.equal(line.kind, 'order line');
	assert.equal(line.id, 'l2');
	assert.equal(open('/runs/[id]', { id: 's1' }, '/runs/s1').kind, 'pipeline');

	assert.equal(pageIcon('/orders/new'), 'add');
	assert.equal(pageIcon('/orders/o1?tab=open'), 'inbox');
	assert.equal(pageIcon('/orders-archive'), 'arrow-forward');
	assert.equal(pageIcon('/settings/teams/t1'), 'inbox');
	assert.equal(pageIcon('/settings/members'), 'person-add');
	assert.equal(addedItemIcon('order'), 'inbox');
});

test('added suggestions are asked for with what Home knows, and a failure adds none', async () => {
	extendAssistant({
		suggestions: async ({ gettingStarted }) =>
			gettingStarted ? [] : [{ text: 'Which orders are late?', provider: 'postgresql' }]
	});
	assert.deepEqual(await addedSuggestions({ gettingStarted: true }), []);
	assert.deepEqual(await addedSuggestions({ gettingStarted: false }), [
		{ text: 'Which orders are late?', provider: 'postgresql' }
	]);
	// Adding something else later keeps them
	extendAssistant({ itemIcons: { parcel: 'inbox' } });
	assert.equal((await addedSuggestions({ gettingStarted: false })).length, 1);
	extendAssistant({ suggestions: () => Promise.reject(new Error('offline')) });
	assert.deepEqual(await addedSuggestions({ gettingStarted: false }), []);
});

test('one question a day, steady within it, and all of them at the start', () => {
	const all = ['a', 'b', 'c'];
	const at = (day: number, hour: number) =>
		todaysQuestions(all, false, new Date(2026, 11, day, hour))[0];
	assert.equal(at(24, 0), at(24, 23));
	assert.equal(new Set([at(24, 9), at(25, 9), at(26, 9)]).size, 3);
	assert.deepEqual(todaysQuestions(all, true, new Date()), all);
	assert.deepEqual(todaysQuestions([], false, new Date()), []);
});
