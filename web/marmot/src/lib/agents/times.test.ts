import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { mock, test } from 'node:test';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('$app/'))
			return { url: 'data:text/javascript,export const browser=false;', shortCircuit: true };
		try {
			return next(specifier, context);
		} catch (err) {
			if (/^[.#]/.test(specifier) && !specifier.endsWith('.ts'))
				return next(`${specifier}.ts`, context);
			throw err;
		}
	}
});

process.env.TZ = 'Europe/Berlin';
const { dayAt, dayHeading, daysFromToday, formatNext, formatStamp } = await import('./times.ts');

function at<T>(now: string, run: () => T): T {
	mock.timers.enable({ apis: ['Date'], now: new Date(now) });
	try {
		return run();
	} finally {
		mock.timers.reset();
	}
}

test('a time on an agent is the one on the reader’s own clock', () => {
	at('2026-12-23T01:51:00Z', () => {
		assert.equal(formatStamp('2026-12-23T01:50:00Z'), '02:50');
		assert.equal(dayAt('2026-12-23T01:50:00Z'), 'today at 02:50');
		assert.equal(formatNext('2026-12-23T01:55:00Z'), 'Today 02:55');
	});
});

test('the day turns at the reader’s midnight, not at midnight UTC', () => {
	at('2026-12-22T23:30:00Z', () => {
		assert.equal(formatStamp('2026-12-22T22:30:00Z'), 'Yesterday 23:30');
		assert.equal(dayHeading('2026-12-22T23:10:00Z'), 'Today');
		assert.equal(formatNext('2026-12-23T23:10:00Z'), 'Tomorrow 00:10');
	});
});

test('a day the clocks change on is still one day', () => {
	at('2026-03-29T10:00:00Z', () => {
		assert.equal(daysFromToday(new Date('2026-03-28T10:00:00Z')), -1);
		assert.equal(daysFromToday(new Date('2026-03-30T10:00:00Z')), 1);
	});
	at('2026-10-25T10:00:00Z', () => {
		assert.equal(daysFromToday(new Date('2026-10-26T10:00:00Z')), 1);
	});
});
