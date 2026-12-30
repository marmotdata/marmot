import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Message } from './api.ts';
import { pageable, splitQueries } from './queries.ts';

const asks = (id: number) => ({ id, role: 'user', body: { text: 'How many?' } }) as Message;
const says = (id: number) => ({ id, role: 'assistant', body: { text: '12.' } }) as Message;
const ran = (id: number, superseded?: boolean) =>
	({ id, role: 'query', body: { statement: `SELECT ${id}`, superseded } }) as Message;
const ids = (messages: Message[]) => messages.map((msg) => msg.id);

test('the queries an answer does not rest on are apart from its cards', () => {
	const { cards, earlier } = splitQueries([ran(2, true), ran(3), ran(4, true), says(5), ran(6)]);
	assert.deepEqual(
		[ids(cards), ids(earlier)],
		[
			[3, 6],
			[2, 4]
		]
	);
});

test('a page is offered once an answer, under the last card it rests on', () => {
	const first = [asks(1), ran(2), ran(3), ran(4, true), says(5)];
	assert.deepEqual(pageable(first, false), { 3: { question: 1, query: 4 } });
	assert.deepEqual(pageable([...first, asks(6), ran(7, true), says(8)], false), {
		3: { question: 1, query: 4 }
	});
	assert.deepEqual(pageable([...first, asks(6), ran(7), says(8)], true), {
		3: { question: 1, query: 4 }
	});
	assert.deepEqual(pageable([ran(2)], false), {});
});
