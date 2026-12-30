import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileOf, type LandBody } from './body.ts';
import { HALF, shapeGround, type Ground } from './ground.ts';
import { company, heightOf } from './testing/made.ts';

const words = { more: (n: number) => `${n} more`, unsorted: 'none' };
const COLUMNS = 220;
const ROWS = 162;
const shape = (body: LandBody): Ground =>
	shapeGround(fileOf(body, '', null, words), HALF, COLUMNS, ROWS);

test('a summit stands as high as the file says, for every place', () => {
	const ground = shape(company());
	for (const p of ground.places)
		assert.ok(
			Math.abs(p.peak.y - (p.place.height ?? 0)) < 0.04,
			`${p.place.name}: ${p.peak.y} for ${p.place.height}`
		);
});

test('ten times more is one step higher, whatever else there is', () => {
	const step = (n: number) => heightOf(n * 10) - heightOf(n);
	assert.ok(Math.abs(step(100) - 1 / 6) < 0.002);
	assert.ok(Math.abs(step(100_000) - 1 / 6) < 0.002);
});

test('a height nobody knows is flat ground', () => {
	const body = company();
	const p = body.places[0];
	delete p.height;
	for (const q of p.places ?? []) delete q.height;
	body.ties = [];
	const ground = shape(body);
	assert.ok(ground.places[0].peak.y < 0.1);
});

test('a change in one place leaves the ground of the others as it was', () => {
	const before = company();
	const lies = fileOf(before, '', null, words).places;
	const stay = (body: LandBody): LandBody => ({
		...body,
		places: body.places.map((p, i) => ({ ...p, x: lies[i].x, y: lies[i].y, r: lies[i].r })),
		more: undefined,
		unsorted: undefined,
		// Land rises between linked places by the lower of the two, which would move too
		ties: []
	});
	const a = shape(stay(before));
	const b = shape(stay(company({ p10: { fog: 0, height: 0.6 } })));
	const { x, z, r } = a.places[10];
	let moved = 0;
	for (let q = 0; q < COLUMNS * ROWS; q++) {
		const px = ((q % COLUMNS) / (COLUMNS - 1)) * 2 * HALF.x - HALF.x;
		const pz = (Math.floor(q / COLUMNS) / (ROWS - 1)) * 2 * HALF.z - HALF.z;
		if (Math.hypot(px - x, pz - z) < r * 2.5) continue;
		if (Math.abs(a.shape[q * 4] - b.shape[q * 4]) > 1e-6) moved++;
	}
	assert.equal(moved, 0);
});

test('mist fades, whatever lies beside it', () => {
	const ground = shape(company());
	let thick = 0;
	for (let q = 0; q < COLUMNS * (ROWS - 1); q++) {
		if (ground.shape[q * 4 + 3] < 0.05) continue;
		const here = ground.marks[q * 4];
		thick = Math.max(thick, here);
		for (const next of [q + COLUMNS, ...((q + 1) % COLUMNS ? [q + 1] : [])])
			assert.ok(Math.abs(here - ground.marks[next * 4]) < 0.2, `an edge at ${q}`);
	}
	assert.ok(thick > 0.95);
});

test('red lies only where something is wrong', () => {
	const ground = shape(company());
	const redAt = (id: string) => {
		const c = ground.at.get(id);
		assert.ok(c);
		const i = Math.round(((c.x + HALF.x) / (2 * HALF.x)) * (COLUMNS - 1));
		const j = Math.round(((c.z + HALF.z) / (2 * HALF.z)) * (ROWS - 1));
		return ground.marks[(j * COLUMNS + i) * 4 + 1];
	};
	assert.ok(redAt('p0/p0-0') > 0.5);
	assert.equal(redAt('p3/p3-0'), 0);
});

test('up to 1,500 things each one is a dot, and none is drawn twice', () => {
	const things = [14, 9, 30, 7];
	const body: LandBody = {
		things: 60,
		places: things.map((n, i) => ({ id: `s${i}`, name: `s${i}`, things: n }))
	};
	assert.equal(shape(body).dots.length, 60);
});
