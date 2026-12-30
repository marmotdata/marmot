import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';

// These modules reach the API client, which needs the app's router and leaves file extensions to the bundler; node has neither, and no test here sends a request
const stub = (code: string) => ({ url: `data:text/javascript,${code}`, shortCircuit: true });
registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('$app/'))
			return stub(
				'export const resolve=(p)=>p;export const goto=()=>{};export const browser=false;'
			);
		if (specifier.endsWith('/models/api.ts'))
			return stub(
				'export const listModels=()=>({models:[]});export const getModelDefaults=()=>({});'
			);
		// It reads the ready-made agents, whose schema checks node cannot strip the types of
		if (specifier.endsWith('/rows.ts'))
			return stub("export const dayAt=()=>'';export const expiresLine=()=>'';");
		try {
			return next(specifier, context);
		} catch (err) {
			if (/^[.#]/.test(specifier) && !specifier.endsWith('.ts'))
				return next(`${specifier}.ts`, context);
			throw err;
		}
	}
});

const { draftFromAgent, emptyDraft, inputFromDraft } = await import('./draft.ts');
const { scheduleInWords, triggerSummary } = await import('./format.ts');
const { fromZoneInput, instantOf, toZoneInput, zoneWords } = await import('./zones.ts');

test('a schedule is said on the clock it keeps to', () => {
	assert.equal(
		scheduleInWords('0 9 * * 1', 'America/Toronto'),
		'Every Monday at 09:00 Toronto time'
	);
	assert.equal(scheduleInWords('0 9 * * 1'), 'Every Monday at 09:00 UTC');
	assert.equal(
		scheduleInWords('0 12,18 * * *', 'America/Los_Angeles'),
		'Every day at 12:00 and 18:00 Los Angeles time'
	);
	assert.equal(
		scheduleInWords('0 5-21 * * *', 'Asia/Kolkata'),
		'Every hour from 05:00 to 21:00 Kolkata time'
	);
	assert.match(
		triggerSummary({ type: 'once', run_at: '2027-01-04T14:00:00Z', time_zone: 'America/Toronto' }),
		/09:00 Toronto time$/
	);
	assert.equal(zoneWords('Asia/Calcutta'), 'Kolkata time');
	assert.equal(zoneWords('Etc/GMT-2'), 'UTC+2');
});

test('a time on a clock is the instant it shows it', () => {
	for (const [wall, zone, iso] of [
		['2027-03-13T09:00', 'America/Toronto', '2027-03-13T14:00:00.000Z'],
		['2027-03-14T09:00', 'America/Toronto', '2027-03-14T13:00:00.000Z'],
		['2027-11-07T01:30', 'America/Toronto', '2027-11-07T05:30:00.000Z'],
		['2027-03-28T09:00', 'Europe/London', '2027-03-28T08:00:00.000Z'],
		['2027-01-04T05:00', 'Asia/Kolkata', '2027-01-03T23:30:00.000Z'],
		['2027-01-04T05:00', '', '2027-01-04T05:00:00.000Z']
	]) {
		assert.equal(fromZoneInput(wall, zone), iso, `${wall} ${zone}`);
		assert.equal(toZoneInput(iso, zone), wall, `${iso} ${zone}`);
	}
	// Half past two does not come in Toronto that night
	assert.equal(
		instantOf(new Date('2027-03-14T02:30:00Z'), 'America/Toronto').toISOString(),
		'2027-03-14T07:30:00.000Z'
	);
});

test('an agent keeps the time zone it was saved with', () => {
	const stored = {
		...inputFromDraft({ ...emptyDraft(), prompt: 'Count', when: 'schedule' }),
		enabled: true,
		actions: []
	};
	for (const trigger of [
		{ type: 'schedule', cron: '0 9 * * 1', time_zone: 'America/Toronto' },
		{ type: 'schedule', cron: '0 9 * * 1' },
		{ type: 'once', run_at: '2027-01-04T14:00:00.000Z', time_zone: 'America/Toronto' }
	] as const) {
		const again = inputFromDraft(draftFromAgent({ ...stored, trigger } as never)).trigger;
		assert.deepEqual(JSON.parse(JSON.stringify(again)), trigger);
	}
});

test('a one-time run keeps its exact time until someone changes it, so that saving does not run it again', () => {
	const stored = {
		...inputFromDraft({ ...emptyDraft(), prompt: 'Count', when: 'schedule' }),
		enabled: true,
		actions: []
	};
	const time_zone = 'America/Toronto';
	// Seconds, and the second half past one of the night the clock goes back
	for (const run_at of ['2027-01-04T14:00:30.123456Z', '2027-11-07T06:30:00Z']) {
		const draft = draftFromAgent({
			...stored,
			trigger: { type: 'once', run_at, time_zone }
		} as never);
		assert.equal(inputFromDraft({ ...draft, prompt: 'Count again' }).trigger?.run_at, run_at);
		assert.equal(
			inputFromDraft({ ...draft, runAt: '2027-02-01T09:00' }).trigger?.run_at,
			'2027-02-01T14:00:00.000Z'
		);
		assert.notEqual(inputFromDraft({ ...draft, zone: 'Asia/Kolkata' }).trigger?.run_at, run_at);
	}
});
