import assert from 'node:assert/strict';
import { test } from 'node:test';
import { contrast, isColor, lost, mostly, readable } from './brand.ts';

test('any colour can be read on a light and on a dark page', () => {
	const steps = [0, 51, 102, 153, 204, 255].map((n) => n.toString(16).padStart(2, '0'));
	for (const r of steps)
		for (const g of steps)
			for (const b of steps) {
				const color = `#${r}${g}${b}`;
				for (const ground of ['#fdfbfa', '#ffffff', '#f4f1ee'])
					assert.ok(contrast(readable(color, 'light'), ground) >= 4.5, `${color} on ${ground}`);
				for (const ground of ['#151210', '#1c1916', '#26221f'])
					assert.ok(contrast(readable(color, 'dark'), ground) >= 4.5, `${color} on ${ground}`);
			}
});

test('a colour that can be read stays as it was chosen', () => {
	assert.equal(readable('#0b5cad', 'light'), '#0b5cad');
	assert.equal(readable('#ffee00', 'dark'), '#ffee00');
	assert.notEqual(readable('#ffee00', 'light'), '#ffee00');
});

test('contrast is that of WCAG', () => {
	assert.equal(contrast('#000000', '#ffffff'), 21);
	assert.equal(contrast('#777777', '#777777'), 1);
	assert.equal(contrast('#777777', '#ffffff').toFixed(2), '4.48');
});

test('only six digits are a colour', () => {
	for (const good of ['#ffee00', '#FFEE00']) assert.ok(isColor(good));
	for (const bad of ['', 'red', '#fff', '#ffee00;', 'ffee00', ' #ffee00']) assert.ok(!isColor(bad));
});

test('a logo is lost where nothing sets it off', () => {
	const image = (grey: number, clear: number) =>
		Array.from({ length: 100 }, (_, i) => [grey, grey, grey, i < clear ? 0 : 255]).flat();
	assert.deepEqual(lost(image(255, 40)), { lost_on_light: true, lost_on_dark: false });
	assert.deepEqual(lost(image(0, 40)), { lost_on_light: false, lost_on_dark: true });
	assert.deepEqual(lost(image(255, 0)), {});
	assert.equal(lost(image(255, 100)), undefined);
	const both = [...image(255, 50).slice(200), ...image(0, 50)];
	assert.deepEqual(lost(both), { lost_on_light: true, lost_on_dark: true });
});

test('the colour of a logo is the one that most of it has', () => {
	const [red, blue, black] = [
		[200, 30, 40, 255],
		[20, 60, 200, 255],
		[10, 10, 10, 255]
	];
	const clear = [200, 30, 40, 0];
	assert.equal(mostly([red, clear].flat()), '#c81e28');
	assert.equal(mostly([red, black, black].flat()), '#c81e28');
	assert.equal(mostly([red, blue].flat()), undefined);
	assert.equal(mostly([black, black].flat()), undefined);
	assert.equal(mostly([red, ...Array(11).fill(black)].flat()), undefined);
	assert.equal(mostly(clear), undefined);
});
