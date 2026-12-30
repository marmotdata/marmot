import assert from 'node:assert/strict';
import { test } from 'node:test';
import { putTags, type Box, type Tag } from './tags.ts';

const ROOM = { width: 800, height: 400, inset: 8 };
const tag = (key: string, x: number, y: number, rank: number): Tag => ({
	key,
	place: key,
	x,
	y,
	width: 90,
	height: 18,
	rank
});

test('no two names lie on each other, nor on what is taken, nor over the edge', () => {
	const tags = Array.from({ length: 24 }, (_, i) =>
		tag(`t${i}`, (i * 137) % 800, 60 + ((i * 53) % 320), i)
	);
	const taken: Box[] = [[600, 0, 800, 40]];
	const put = [...putTags(tags, ROOM, taken, new Map()).values()].filter((p) => p.shown);
	assert.ok(put.length > 10);
	const boxes = put.map((p): Box => [p.x, p.y, p.x + 90, p.y + 18]);
	const hits = (a: Box, b: Box) => a[0] < b[2] && a[2] > b[0] && a[1] < b[3] && a[3] > b[1];
	boxes.forEach((a, i) => {
		assert.ok(a[0] >= 8 && a[2] <= 792);
		assert.ok(!hits(a, taken[0]));
		for (const b of boxes.slice(i + 1)) assert.ok(!hits(a, b));
	});
});

test('the more important of two names in one spot is shown', () => {
	const many = Array.from({ length: 40 }, (_, i) => tag(`t${i}`, 400, 200, 40 - i));
	const put = putTags(many, ROOM, [], new Map());
	assert.ok(put.get('t39')?.shown);
	assert.ok(!put.get('t0')?.shown);
});

test('a name keeps its spot when its place moves a little', () => {
	const stood = new Map();
	const other = tag('a', 400, 200, 0);
	const first = putTags([other, tag('b', 405, 204, 1)], ROOM, [], stood).get('b');
	const alone = putTags([tag('b', 407, 205, 1)], ROOM, [], stood).get('b');
	assert.ok(first && alone);
	assert.ok(Math.abs(first.x - alone.x) < 4 && Math.abs(first.y - alone.y) < 4);
});
