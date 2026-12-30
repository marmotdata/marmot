import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Message } from '../assistant/api.ts';
import { lightOn, namedLast } from './answer.ts';
import { fileOf } from './body.ts';
import { glowFrom } from './glow.ts';
import { HALF, shapeGround } from './ground.ts';
import { company, insideOf } from './testing/made.ts';

const words = { more: (n: number) => `${n} more`, unsorted: 'In no place yet' };
const whole = fileOf(company(), '', null, words);
const orders = fileOf(insideOf(company(), 'p0')!, 'p0', whole, words);
const say = (role: Message['role'], body: Message['body'] = {}): Message => ({
	id: 1,
	role,
	body,
	created_at: ''
});

test('only the newest answer counts, and asking again forgets it', () => {
	const first = [say('user'), say('step', { named: ['a', 'b'] }), say('assistant')];
	assert.deepEqual(namedLast(first), ['a', 'b']);
	assert.deepEqual(namedLast([...first, say('user')]), []);
	assert.deepEqual(
		namedLast([
			say('user'),
			say('step', { named: ['a', 'b'] }),
			say('step', { named: ['c', 'a'] })
		]),
		['a', 'b', 'c']
	);
	assert.deepEqual(namedLast([say('user'), say('step'), say('assistant')]), []);
	assert.deepEqual(namedLast([]), []);
});

test('the cause is lit first, and each spot once with how many of the things lie there', () => {
	const light = lightOn(whole, [
		{ id: 'x', place: 'p3', inner: 'p3-2' },
		{ id: 'y', place: 'p0', inner: 'p0-1' },
		{ id: 'z', place: 'p0', inner: 'p0-1' }
	]);
	assert.equal(light?.from, 'p3/p3-2');
	assert.deepEqual(light?.to, [
		['p3/p3-2', 1],
		['p0/p0-1', 2]
	]);
});

test('inside a place only what lies there is lit', () => {
	const things = [
		{ id: 'x', place: 'p3', inner: 'p3-2' },
		{ id: 'y', place: 'p0', inner: 'p0-1' }
	];
	assert.deepEqual(lightOn(orders, things)?.to, [['p0-1', 1]]);
	assert.equal(lightOn(orders, things.slice(0, 1)), null);
});

test('nothing named, or named where nothing is drawn, lights nothing', () => {
	assert.equal(lightOn(whole, []), null);
	assert.equal(lightOn(whole, [{ id: 'x', place: 'not listed' }]), null);
});

test('the light claims no way between the things, and reaches them in their order', () => {
	const ground = shapeGround(whole, HALF, 60, 44);
	const light = lightOn(
		whole,
		['p16', 'p0', 'p5'].map((place, i) => ({ id: String(i), place }))
	)!;
	const glow = glowFrom(ground, light)!;
	assert.deepEqual([glow.ways, glow.motes], [[], []]);
	assert.deepEqual([...glow.lit.keys()], ['p16', 'p0', 'p5']);
	const first = (id: string) =>
		Math.min(...glow.dots.filter((t, i) => t >= 0 && ground.dots[i].cell.place.id === id));
	assert.ok(first('p16') < first('p0') && first('p0') < first('p5'));
});

test('one thing named in a full place lights one dot of it, not all', () => {
	const { places, ...rest } = company();
	const small = places.map((p) => ({ ...p, things: 12, wrong: 0, new: 0, places: undefined }));
	const file = fileOf({ ...rest, things: 216, places: small }, '', null, words);
	const ground = shapeGround(file, HALF, 60, 44);
	const at = ground.dots[0].cell.place.id;
	const many = ground.dots.filter((dot) => dot.cell.place.id === at).length;
	assert.ok(many > 1);
	const glow = glowFrom(ground, lightOn(file, [{ id: 'x', place: at }])!)!;
	assert.equal(glow.dots.filter((time) => time >= 0).length, 1);
});
