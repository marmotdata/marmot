import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';

registerHooks({
	resolve: (specifier, context, next) =>
		specifier.startsWith('$app/')
			? {
					url: 'data:text/javascript,export const browser=false,dev=false;export const goto=()=>{},invalidateAll=()=>{},resolve=(p)=>p,base="";export const page={}',
					shortCircuit: true
				}
			: next(specifier, context)
});
const { costWords, lastMonths, monthBeside, monthName, tokenWords } = await import('./usage.ts');

const used = { calls: 2, input_tokens: 1_000_000, output_tokens: 200_000, unpriced_tokens: 0 };

test('a cost nobody knows is unknown, and a model priced at nothing costs nothing', () => {
	assert.equal(
		costWords({ ...used, unpriced_tokens: 1_200_000, cost_status: 'unknown' }),
		'Cost unknown'
	);
	assert.equal(costWords({ ...used, cost_usd: 0, cost_status: 'actual' }), '');
	assert.equal(costWords({ ...used, cost_usd: 0, cost_status: 'actual' }, true), '');
	assert.equal(costWords({ ...used, cost_usd: 0, unpriced_tokens: 5 }, true), 'Cost unknown');
	assert.equal(costWords({ ...used, calls: 0 }), '');
});

test('a cost known in part says so', () => {
	const part = {
		...used,
		cost_usd: 4.2,
		unpriced_tokens: 300_000,
		cost_status: 'unknown' as const
	};
	assert.equal(costWords(part), 'at least $4.20');
	assert.equal(costWords({ ...part, cost_usd: 0.0004 }), 'Cost unknown');
	assert.equal(costWords(part, true), '$4.20, plus 300K tokens on models with no price');
});

test('an estimate and a cost under a cent are not given as exact', () => {
	assert.equal(costWords({ ...used, cost_usd: 1.5, cost_status: 'estimated' }), 'about $1.50');
	assert.equal(costWords({ ...used, cost_usd: 0.0004, cost_status: 'actual' }), 'under $0.01');
	assert.equal(tokenWords(used), '1.2M tokens');
});

test('months are counted in UTC', () => {
	assert.deepEqual(lastMonths(3, new Date('2027-02-01T01:00:00+02:00')), [
		'2027-01',
		'2026-12',
		'2026-11'
	]);
	assert.equal(monthBeside('2026-12', 1), '2027-01');
	assert.equal(monthBeside('2027-01', -1), '2026-12');
	assert.equal(monthName('2026-12'), 'December 2026');
});
