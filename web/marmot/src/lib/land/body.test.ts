import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileOf, UNSORTED } from './body.ts';
import { glowFrom } from './glow.ts';
import { HALF, shapeGround } from './ground.ts';
import { bare, company, insideOf } from './testing/made.ts';
import { unknownIn } from './words.ts';

const words = { more: (n: number) => `${n} more`, unsorted: 'none' };

test('what the server leaves out stays unknown and is never nought', () => {
	const file = fileOf(bare(company()), '', null, words);
	const p = file.places[0];
	assert.deepEqual(file.reads, { health: false, need: false });
	assert.equal(p.height, undefined);
	assert.equal(p.count.depend, undefined);
	assert.equal(p.count.known, undefined);
	assert.equal(file.count.wrong, undefined);
});

test('the same answer always lies the same, and no middle of a place lies on another', () => {
	const a = fileOf(company(), '', null, words);
	assert.deepEqual(a, fileOf(company(), '', null, words));
	for (const p of a.places) {
		assert.ok(Math.abs(p.x) + p.r < HALF.x * 1.1 && Math.abs(p.y) + p.r < HALF.z * 1.1, p.name);
		for (const q of a.places)
			if (p !== q) assert.ok(Math.hypot(p.x - q.x, p.y - q.y) > Math.max(p.r, q.r), p.name);
	}
});

test('places the server has put somewhere stay there', () => {
	const body = company();
	body.more = undefined;
	body.unsorted = undefined;
	body.places = body.places.map((p, i) => ({ ...p, x: i / 20 - 0.5, y: 0.1, r: 0.1 }));
	const file = fileOf(body, '', null, words);
	assert.equal(file.places[3].x, 3 / 20 - 0.5);
});

test('on going in the parts lie where they were seen from above', () => {
	const whole = fileOf(company(), '', null, words);
	const level = fileOf(insideOf(company(), 'p0') ?? { things: 0, places: [] }, 'p0', whole, words);
	const door = shapeGround(whole, HALF, 60, 40).places[0];
	for (const [i, part] of (door.place.parts ?? []).entries()) {
		assert.ok(Math.abs((part.x - door.x) / door.inner[0] - level.places[i].x) < 1e-6);
		assert.ok(Math.abs((part.y - door.z) / door.inner[1] - level.places[i].y) < 1e-6);
	}
	assert.deepEqual(
		level.trail.map((t) => t.name),
		['', 'Orders']
	);
});

test('things in no place are mist that nobody can go into', () => {
	const file = fileOf(company(), '', null, words);
	const p = file.places.find((q) => q.id === UNSORTED);
	assert.equal(p?.fog, 1);
	assert.equal(p?.open, false);
});

test('a place too full to draw says how many are left out', () => {
	const members = ['a', 'b'].map((id) => ({ id, name: id, type: 'Table', mrn: id }));
	const file = fileOf({ id: 'x', name: 'x', things: 12, places: [], members }, 'x', null, words);
	assert.equal(file.rest, 10);
	assert.equal(file.places[0].open, false);
	assert.equal(file.places[0].type, 'Table');
});

test('a thing tells whether it is understood only where the server does', () => {
	const members = [1, 0, undefined].map((fog, i) => ({
		id: `t${i}`,
		name: `t${i}`,
		type: 'Table',
		mrn: `t${i}`,
		fog
	}));
	const file = fileOf({ id: 'x', name: 'x', things: 3, places: [], members }, 'x', null, words);
	assert.deepEqual(file.places.map(unknownIn), [1, 0, undefined]);
});

test('a way is dotted where links only say what is installed by what', () => {
	const body = company();
	const [[a, b]] = body.ties!;
	const way = (ties: typeof body.ties) => {
		const ground = shapeGround(fileOf({ ...body, ties }, '', null, words), HALF, 60, 40);
		return glowFrom(ground, { from: a, to: [[b, 3]] })?.ways[0].dotted;
	};
	assert.equal(way([[a, b, 0.5, 2, 'install']]), true);
	assert.equal(way([[b, a, 0.5, 2]]), false);
});
