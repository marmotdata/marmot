import assert from 'node:assert/strict';
import { test } from 'node:test';
import { pageIcon } from './buttons.ts';
import { pageContext } from './pageContext.ts';
import { addedItemIcon, addedSuggestions, extendAssistant, pickSuggestion } from './registry.ts';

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

test('picking a suggestion runs what it does, or asks it when it does nothing', () => {
	const done: string[] = [];
	const offered = [
		{ text: 'Show me  around', run: () => void done.push('tour') },
		{ text: 'Which orders are late?' }
	];
	const ask = (text: string) => void done.push(`asked ${text}`);
	pickSuggestion(offered, 'Show me around', ask);
	pickSuggestion(offered, 'Which orders are late?', ask);
	pickSuggestion(offered, 'Something else', ask);
	assert.deepEqual(done, ['tour', 'asked Which orders are late?', 'asked Something else']);
});
