import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { Agent, AgentProposal, TriggerDetail, WaitingProposal } from './api.ts';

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

const { ApiError } = await import('../stores/toast.ts');
const { AgentFieldsError, signedRequestExample } = await import('./api.ts');
const {
	draftErrorsFrom,
	draftFromAgent,
	emptyDraft,
	firstRunIsSafe,
	inputFromDraft,
	openForErrors,
	readsUntraced,
	validateDraft
} = await import('./draft.ts');
const { agentsQueryString, isFiltered, parseAgentsQuery, showsObserved } =
	await import('./listQuery.ts');
const { outcomeBadge } = await import('./format.ts');
const { limitReached, modelOfMonth, spentWords } = await import('./month.ts');
const { heldModel, isSwitchedOff, modelGap } = await import('./models.ts');
const { accessWords, takeoverWords } = await import('./ownership.ts');
const { costWords } = await import('./cost.ts');
const { draftRefusal } = await import('./redraft.ts');
const { differences } = await import('./steps.ts');
const { proposalItem, waitingItem } = await import('./waiting.ts');
const { shortTools } = await import('./steps.ts');
const { lowerFirst } = await import('./events.ts');
const { limitsInWords } = await import('./limits.ts');
const { runOnPast, startEvents } = await import('./trigger.ts');

const ada = { type: 'user', id: 'b', name: 'Ada' } as const;
const alice = { type: 'user', id: 'a', name: 'Alice' } as const;

test('what the API refuses lands at its field as a sentence, and the rest is kept', () => {
	const { errors, rest } = draftErrorsFrom([
		{ field: 'trigger.cron', message: 'is not a cron expression' },
		{ field: 'actions[1].approvers[0].id', message: 'cannot approve this' },
		{ field: 'actions[0].approvals', message: 'needs one approval' },
		{ field: 'reports_to.id', message: 'is not there' },
		{ field: 'limits.max_steps', message: 'is too high' }
	]);
	assert.equal(errors['cron'], 'Is not a cron expression');
	assert.equal(errors['actions.1.approvers'], 'Cannot approve this');
	assert.equal(errors['actions.0'], 'Needs one approval');
	assert.equal(errors['reportsTo'], 'Is not there');
	assert.equal(rest.length, 1);
	assert.match(rest[0], /is too high/i);
});

test('every part with a problem opens', () => {
	const actions = [{ risk: 0 }, { risk: 2 }];
	assert.deepEqual(openForErrors({ 'actions.0': 'x' }, actions), { steps: ['reads'], more: false });
	assert.deepEqual(openForErrors({ 'actions.1.approvers': 'x', reportsTo: 'y' }, actions), {
		steps: ['changes'],
		more: true
	});
	assert.deepEqual(openForErrors({ cron: 'x' }, actions), { steps: ['when'], more: false });
});

test('a service account is sent back only when the agent keeps it', () => {
	const draft = { ...emptyDraft(), prompt: 'Look' };
	assert.ok(!('run_as_service_account_id' in inputFromDraft(draft)));
	const kept = inputFromDraft({ ...draft, runAs: 'service_account', serviceAccountId: 's1' });
	assert.equal(kept.run_as_service_account_id, 's1');
});

test('the signed example signs the timestamp, a full stop and the body', () => {
	const script = signedRequestExample('https://marmot.example.com/hook')
		.replace('the secret above', 'jW78xGws')
		.replace('$(date +%s)', '1797974000')
		.replace(/\ncurl[\s\S]*$/, '\nprintf %s "$sig"');
	const sent = execFileSync('sh', ['-c', script], { encoding: 'utf8' });
	const want = createHmac('sha256', 'jW78xGws')
		.update('1797974000.{"title": "Nightly load failed"}')
		.digest('hex');
	assert.equal(sent, want);
	assert.match(signedRequestExample('u'), /ts=\$\(date \+%s\)/);
});

test('no model is not the same as switched off', () => {
	assert.equal(modelGap({ enabled: false, reason: 'no_model' }), 'none');
	assert.equal(modelGap({ enabled: false, reason: 'no_default' }), 'no-default');
	assert.equal(modelGap({ enabled: false, reason: 'model_unavailable' }), 'unavailable');
	assert.equal(modelGap({ enabled: true }), '');
	assert.equal(isSwitchedOff({ enabled: false, reason: 'disabled' }), true);
	assert.equal(isSwitchedOff({ enabled: false, reason: 'no_model' }), false);
	assert.equal(isSwitchedOff({ enabled: true }), false);
});

test('a takeover names who loses the agent and whose access it gets', () => {
	const mine = { owner: ada, run_as: { ...ada, name: 'ada' } } as Agent;
	assert.equal(takeoverWords(mine), '');
	assert.equal(accessWords(mine), "Runs with Ada's access");
	const words = takeoverWords({
		owner: alice,
		run_as: { ...alice, name: 'alice' },
		takeover: { owner: ada, run_as: { ...ada, name: 'ada' } }
	} as Agent);
	assert.match(words, /Ada/);
	assert.match(words, /Alice/);
	const kept = takeoverWords({
		owner: alice,
		run_as: { type: 'service_account', id: 's', name: 'reporter' },
		takeover: { owner: ada, run_as: { type: 'service_account', id: 's', name: 'reporter' } }
	} as Agent);
	assert.match(kept, /reporter/);
});

test('a waiting change says why nobody can approve it, before who would', () => {
	const change = {
		id: 'c1',
		summary: 'Pause orders_daily',
		status: 'pending',
		approvals: [],
		approvals_required: 2,
		approvers: [],
		proposed_at: new Date().toISOString(),
		expires_at: new Date(Date.now() + 3_600_000).toISOString()
	};
	const can = (code: string, reason: string) => ({ approve: { allowed: false, code, reason } });
	const held = proposalItem(
		{ ...change, can: can('paused', 'The agent is paused.') } as unknown as AgentProposal,
		'run'
	);
	assert.equal(held.sub, 'The agent is paused.');
	assert.equal(held.yours, false);
	const others = proposalItem(
		{ ...change, can: can('not_allowed', 'You may not approve this.') } as unknown as AgentProposal,
		'run'
	);
	assert.match(others.sub, /0 of 2/);
	assert.equal(
		others.yours,
		false,
		'a member who may not approve it is not told that it needs them'
	);
	const yours = proposalItem(
		{ ...change, can: { approve: { allowed: true } } } as unknown as AgentProposal,
		'run'
	);
	assert.equal(yours.yours, true);
	const starting = proposalItem(
		{ ...change, can: can('starting', 'Try again in a moment.') } as unknown as AgentProposal,
		'run'
	);
	assert.match(starting.sub, /0 of 2/, 'what passes by itself is not worth a word');
	const undo = proposalItem(
		{
			...change,
			undo_of: 'c0',
			undo_asked_by: 'Ada',
			run_as: { name: 'reporter' },
			can: can('paused', '')
		} as unknown as AgentProposal,
		'agent'
	);
	assert.match(undo.sub, /^Ada asked to undo/);
	const inOverview = waitingItem({
		...change,
		approvals: 0,
		approvals_required: 1,
		task_name: 'On-call',
		undo_of: 'c0',
		undo_asked_by: 'Ada',
		can_approve: false
	} as unknown as WaitingProposal);
	assert.equal(inOverview.yours, false, 'the server says so, such as while its agent is paused');
	assert.equal(inOverview.sub, 'Ada asked to undo a change');
});

test('a draft refusal the person can act on is said, anything else is not', () => {
	assert.equal(
		draftRefusal(new ApiError({ message: 'Try again soon', status: 503, code: 'busy' })),
		'Try again soon'
	);
	assert.equal(
		draftRefusal(new ApiError({ message: 'Ask it', status: 409, code: 'not_a_request' })),
		'Ask it'
	);
	assert.equal(
		draftRefusal(new ApiError({ message: 'broke', status: 502, code: 'draft_failed' })),
		''
	);
	assert.equal(
		draftRefusal(
			new ApiError({
				message: 'Marmot could not reach the model.',
				status: 502,
				code: 'model_failed'
			})
		),
		'Marmot could not reach the model.'
	);
	const secret = new AgentFieldsError({ message: 'x', status: 400, code: 'secret_refused' }, [
		{ field: 'description', message: 'Looks like it holds a password' }
	]);
	assert.equal(draftRefusal(secret), 'Looks like it holds a password');
});

test('hidden characters in what started a run are shown', () => {
	const detail = {
		events: [
			{
				event: 'webhook.received',
				title: 'Load\u202e failed',
				payload: '{"a":"<b>x</b>"}',
				payload_cut: true
			}
		]
	} as unknown as TriggerDetail;
	const [event] = startEvents(detail);
	assert.ok(!JSON.stringify(event).includes('\u202e'));
	assert.equal(event.cut, true);
	assert.ok(event.payload.includes('<b>x</b>'));
});

test('only what another system sent is said to be', () => {
	const detail = {
		events: [
			{ type: 'asset.created', name: 'orders', at: '2026-12-01T09:00:00Z' },
			{ type: 'ingestion.finished', pipeline: 'warehouse', at: '2026-12-01T09:00:00Z' },
			{ event: 'webhook.received', source: 'shop', observed_at: '2026-12-01T09:00:00Z' }
		],
		alerts: [{ event: 'alert.firing', trigger: 'HighLag', observed_at: '2026-12-01T09:00:00Z' }]
	} as unknown as TriggerDetail;
	assert.deepEqual(
		startEvents(detail).map((e) => e.outside),
		[true, false, false, true]
	);
});

test('a cost is an estimate, and a free model or one with no price says nothing', () => {
	assert.equal(costWords(0.0099), 'About $0.01');
	assert.equal(costWords(1.234), 'About $1.23');
	assert.equal(costWords(0.0002), 'Under $0.01');
	assert.equal(costWords(0), '');
	assert.equal(costWords(undefined), '');
});

test('a short card names what runs without asking before anything it leaves out', () => {
	const tool = (source: string, title: string, risk: number, approvals: number) => ({
		...{ source, title, risk, approvals, action: title.toLowerCase(), reversibility: 'reversible' },
		...{ approvers: [], anyTarget: false, params: {} }
	});
	const small = shortTools([tool('prod', 'Status', 0, 0), tool('prod', 'Scale', 2, 1)]);
	assert.equal(small.uses, 'prod · 1 tool');
	assert.deepEqual(
		small.changes.map((c) => [c.title, c.asks]),
		[['Scale', true]]
	);
	assert.equal(small.more, 0);

	const free = ['Post', 'Tag', 'Note', 'Pin'].map((t) => tool('chat', t, 1, 0));
	const large = shortTools([tool('prod', 'Scale', 2, 1), tool('prod', 'Restart', 2, 1), ...free]);
	assert.equal(large.changes.filter((c) => !c.asks).length, 4);
	assert.equal(large.changes[0].title, 'Post on chat');
	assert.equal(large.more, 2);
});

test('a review of changed instructions says only what else changes', () => {
	const pause = {
		source: 'airflow',
		action: 'pause_dag',
		title: 'Pause a DAG',
		approvals: 1,
		approvers: [],
		anyTarget: false,
		params: {},
		risk: 1,
		reversibility: 'reversible'
	};
	const before = { ...emptyDraft(), prompt: 'Look at the DAGs', actions: [pause] };
	assert.deepEqual(differences(before, { ...before, prompt: 'Look at every DAG' }), []);
	const after = { ...before, when: 'event' as const, actions: [] };
	const said = differences(before, after);
	assert.equal(said.length, 2);
	assert.match(said[1], /Pause a DAG/);
	assert.equal(differences(after, before).length, 2);
	assert.equal(differences(before, { ...before, actions: [{ ...pause, approvals: 2 }] }).length, 1);
});

test('an agent’s limits are said with their names, and a time that is not whole minutes is not rounded', () => {
	const limits = { max_steps: 25, max_queries: 10, max_rows: 500, max_tokens: 200000 };
	assert.deepEqual(limitsInWords({ ...limits, timeout_seconds: 300 }), [
		'Steps: 25',
		'Queries: 10',
		'Rows per query: 500',
		'Tokens: 200,000',
		'Time limit: 5 minutes'
	]);
	assert.deepEqual(limitsInWords({ timeout_seconds: 90 }), ['Time limit: 90 seconds']);
	assert.deepEqual(limitsInWords(undefined), []);
});

const { scheduleInWords, triggerSummary } = await import('./format.ts');
const { cellText } = await import('./template.ts');
const { onlyWords } = await import('./summary.ts');

test('a regular schedule reads as how often it runs', () => {
	for (const [cron, words] of [
		['0/5 * * * *', 'Every 5 minutes'],
		['0,5,10,15,20,25,30,35,40,45,50,55 * * * *', 'Every 5 minutes'],
		['0 */2 * * *', 'Every 2 hours'],
		['0 * * * *', 'Every hour'],
		['30 */2 * * *', 'Every 2 hours at minute 30'],
		['0 8 * * 1', 'Every Monday at 08:00 UTC']
	])
		assert.equal(scheduleInWords(cron), words, cron);
});

test('an event is said in words', () => {
	const event = (on: object) =>
		triggerSummary({
			type: 'event',
			on: { source_kind: 'plugin', plugin: 'airflow', ...on }
		} as never);
	assert.equal(event({ events: ['dag_run_failed'] }), 'DAG run failed, from Airflow');
	const pipelines = { source_kind: 'pipelines', plugin: '', events: ['ingestion.finished'] };
	assert.match(event({ ...pipelines, filter: { result: 'failed' } }), /^An ingestion run fails, /);
	assert.match(event(pipelines), /^An ingestion run finishes, /);
	const draft = emptyDraft();
	draft.on = { ...draft.on, kind: 'pipelines', events: ['ingestion.finished'], result: 'failed' };
	assert.equal(onlyWords(draft.on), '');
});

test('a time in a result table reads as a person writes it', () => {
	assert.equal(cellText('2026-12-21T00:00:00Z'), '2026-12-21');
	assert.equal(cellText('2026-12-21T10:30:00+01:00'), '2026-12-21 09:30 UTC');
	assert.equal(cellText('2026-12-21T09:30:05.12Z'), '2026-12-21 09:30:05 UTC');
	assert.equal(cellText('order 2026-12-21T00:00:00Z'), 'order 2026-12-21T00:00:00Z');
});

test('a run someone started says which event it was given', () => {
	const at = new Date();
	at.setHours(10, 12, 0, 0);
	const alerts = [{ event: 'webhook.received', observed_at: at.toISOString() }];
	assert.equal(
		runOnPast({ trigger: 'manual', trigger_detail: { alerts } }),
		'Run manually with the request received today at 10:12.'
	);
	assert.equal(runOnPast({ trigger: 'event', trigger_detail: { alerts } }), '');
	assert.equal(runOnPast({ trigger: 'manual' }), '');
});

test('what starts an agent keeps the capitals of a name', () => {
	for (const [text, want] of [
		['DAG run failed', 'DAG run failed'],
		['SLA missed', 'SLA missed'],
		['BigQuery job failed', 'BigQuery job failed'],
		['Unhealthy workload', 'unhealthy workload'],
		['A table appears', 'a table appears'],
		['dbt model failed', 'dbt model failed'],
		['Build of CI failed', 'build of CI failed'],
		['', '']
	])
		assert.equal(lowerFirst(text), want);
});

test('a run the rule on sensitive data or a budget stopped says so in words', async () => {
	const { outcomeBadge } = await import('./format.ts');
	const why = (error_code: string) => outcomeBadge({ status: 'failed', error_code }).detail;
	assert.equal(why('sensitive_data'), 'The model may not receive sensitive data');
	assert.equal(why('budget_reached'), 'The monthly limit was reached');
});

test('a run with nothing to report is quiet, and neither a fault nor a result', async () => {
	const { outcomeBadge } = await import('./format.ts');
	assert.deepEqual(outcomeBadge({ status: 'succeeded', outcome: 'nothing_found' }), {
		state: 'skipped',
		label: 'Nothing to report',
		detail: ''
	});
});

test('a channel an agent reports to is named as people write it', async () => {
	const { reportsToName } = await import('./format.ts');
	assert.equal(reportsToName({ type: 'team', id: 't', name: 'Data' }), 'Data');
	const channel = { type: 'channel' as const, id: 'c', provider: 'slack' };
	assert.equal(reportsToName({ ...channel, name: 'data-help' }), '#data-help');
	assert.equal(reportsToName({ ...channel, name: 'homelab', provider: 'telegram' }), 'homelab');
	assert.equal(reportsToName(channel), 'c');
	const draft = { ...emptyDraft(), reportsTo: { ...channel, name: 'x' } };
	assert.deepEqual(inputFromDraft(draft).reports_to, { type: 'channel', id: 'c' });
});

test('an agent that posts what others send says so, and saving it says it was told', async () => {
	const { postsReceived } = await import('./draft.ts');
	const on = (source_kind: string, result?: string) =>
		({ type: 'event', on: { source_kind, events: ['x'], filter: { result } } }) as never;
	const channel = { type: 'channel' as const };
	assert.equal(postsReceived(on('alert'), channel), true);
	assert.equal(postsReceived(on('plugin'), channel), true);
	assert.equal(postsReceived(on('pipelines', 'failed'), channel), true);
	assert.equal(postsReceived(on('pipelines', 'succeeded'), channel), false);
	assert.equal(postsReceived(on('catalogue'), channel), false);
	assert.equal(postsReceived({ type: 'schedule', cron: '0 6 * * *' }, channel), false);
	assert.equal(postsReceived(on('alert'), { type: 'team' }), false);
	assert.equal(postsReceived(on('alert'), null), false);
	assert.equal(inputFromDraft(emptyDraft()).posts_received, undefined);
	const draft = emptyDraft();
	draft.when = 'event';
	draft.on.kind = 'alert';
	draft.reportsTo = { type: 'channel', id: 'c' };
	assert.equal(inputFromDraft(draft).posts_received, true);
});

test('saving an agent keeps the models and the budget the form does not show', async () => {
	const { draftFromAgent } = await import('./draft.ts');
	const models = {
		planning_model_connection_id: 'big',
		fallback_model_connection_id: 'spare',
		monthly_budget_usd: 5
	};
	const agent = { name: 'a', prompt: 'p', enabled: true, trigger: { type: 'manual' } } as Agent;
	const saved = inputFromDraft(draftFromAgent({ ...agent, ...models }));
	assert.deepEqual({ ...saved, ...models }, saved);
	const without = JSON.parse(JSON.stringify(inputFromDraft(draftFromAgent(agent))));
	for (const key of Object.keys(models)) assert.ok(!(key in without), key);
});

test('a new agent runs at once only while nobody has to answer for what the run does', () => {
	type Bindings = Parameters<typeof firstRunIsSafe>[0]['actions'];
	const uses = (...actions: { risk: number; approvals: number }[]) => actions as Bindings;
	const read = { risk: 0, approvals: 0 };
	const asks = { risk: 1, approvals: 1 };
	assert.equal(firstRunIsSafe({ when: 'manual', actions: uses() }, null), true);
	assert.equal(
		firstRunIsSafe({ when: 'schedule', actions: uses(read, asks) }, { type: 'user' }),
		true
	);
	// It would change something on its own
	const free = uses(read, asks, { risk: 1, approvals: 0 });
	assert.equal(firstRunIsSafe({ when: 'schedule', actions: free }, null), false);
	// There is no event yet to run on
	assert.equal(firstRunIsSafe({ when: 'event', actions: uses(read) }, null), false);
	// The result would be posted for everyone in the channel
	assert.equal(firstRunIsSafe({ when: 'manual', actions: uses() }, { type: 'channel' }), false);
});

test('the monthly limit and the other models are saved as chosen, and left out when empty', () => {
	const input = inputFromDraft({
		...emptyDraft(),
		monthlyLimit: ' 12.50 ',
		planningModelId: 'p',
		fallbackModelId: 'f'
	});
	assert.equal(input.monthly_budget_usd, 12.5);
	assert.equal(input.planning_model_connection_id, 'p');
	assert.equal(input.fallback_model_connection_id, 'f');
	const again = draftFromAgent({ ...input, trigger: { type: 'manual' } } as unknown as Agent);
	assert.equal(again.monthlyLimit, '12.5');
	assert.equal(again.planningModelId, 'p');
	assert.equal(again.fallbackModelId, 'f');

	const none = inputFromDraft(emptyDraft());
	for (const field of ['monthly_budget_usd', 'planning_model_connection_id'])
		assert.ok(!(field in none), field);
	assert.ok(!('fallback_model_connection_id' in none));
});

test('a monthly limit that is no amount is refused, and More settings opens on it', () => {
	for (const monthlyLimit of ['0', '-5', 'ten', '0.001', '10-', '5e', '1e999', '1,50', '1.239']) {
		const { monthlyLimit: error } = validateDraft({ ...emptyDraft(), monthlyLimit }, null);
		assert.ok(error, monthlyLimit);
	}
	for (const monthlyLimit of ['', '0.01', '250'])
		assert.ok(!validateDraft({ ...emptyDraft(), monthlyLimit }, null).monthlyLimit, monthlyLimit);
	const same = { ...emptyDraft(), modelConnectionId: 'a', fallbackModelId: 'a' };
	assert.ok(validateDraft(same, null).fallbackModel);
	assert.ok(!validateDraft({ ...same, fallbackModelId: 'b' }, null).fallbackModel);
	const both = { ...same, modelConnectionId: '' };
	assert.ok(validateDraft(both, null, null, 'a').fallbackModel);
	assert.ok(!validateDraft(both, null, null, 'b').fallbackModel);
	const { errors, rest } = draftErrorsFrom([
		{ field: 'monthly_budget_usd', message: 'a' },
		{ field: 'planning_model_connection_id', message: 'b' },
		{ field: 'fallback_model_connection_id', message: 'c' }
	]);
	assert.deepEqual(errors, { monthlyLimit: 'A', planningModel: 'B', fallbackModel: 'C' });
	assert.deepEqual(rest, []);
	for (const key of Object.keys(errors))
		assert.deepEqual(openForErrors({ [key]: 'x' }, []), { steps: [], more: true });
});

const december = {
	month: '2026-12',
	calls: 3,
	input_tokens: 10,
	output_tokens: 5,
	unpriced_tokens: 0,
	models: []
};

test('the month says what was spent against the limit, and never 0 for a cost nobody knows', () => {
	const spent = (month: object, limit?: number) =>
		spentWords({ month: { ...december, ...month }, monthly_budget_usd: limit } as Agent);
	assert.equal(spent({ cost_usd: 1.2 }, 5), '$1.20 of $5.00');
	assert.equal(spent({ calls: 0 }, 5), '$0.00 of $5.00');
	assert.equal(spent({ cost_usd: 0 }), '');
	assert.match(spent({ unpriced_tokens: 15 }, 5), /^Cost unknown.*\$5\.00/);
	assert.match(spent({ cost_usd: 0.001, unpriced_tokens: 15 }, 5), /^Cost unknown, limit/);
	assert.match(spent({ unpriced_tokens: 15 }), /unknown/i);
	assert.doesNotMatch(spent({ unpriced_tokens: 15 }), /\$0/);
	assert.match(spent({ cost_usd: 1, unpriced_tokens: 5 }, 5), /at least/i);
	assert.equal(spentWords({ monthly_budget_usd: 5 } as Agent), '');
	const used = { ...december, connection_id: 'c', name: 'Claude' };
	assert.equal(modelOfMonth({ ...used, slot: 'run' }), 'Claude');
	assert.match(modelOfMonth({ ...used, slot: 'fallback' }), /^Claude, /);
});

test('an agent whose limit is reached says until when, in UTC, and its last run did not fail', () => {
	assert.match(
		limitReached({ limit_reached_until: '2027-01-01T00:00:00Z' }),
		/1 January|January 1/
	);
	assert.equal(limitReached({}), '');
	const once = { limit_reached_until: '2027-01-01T00:00:00Z', trigger: { type: 'once' } } as const;
	assert.match(limitReached({ ...once, next_run_at: '2026-12-24T00:00:00Z' }), /runs then/);
	assert.doesNotMatch(limitReached({ ...once, next_run_at: '2027-02-01T00:00:00Z' }), /runs then/);
	assert.doesNotMatch(limitReached(once), /runs then/);
	const badge = outcomeBadge({ status: 'failed', error_code: 'budget_reached' });
	assert.equal(badge.state, 'cancelled');
	assert.equal(outcomeBadge({ status: 'failed', error_code: 'no_price' }).state, 'failed');
});

test('the list of agents can be narrowed to a model, which only agents Marmot runs have', () => {
	const query = parseAgentsQuery(new URLSearchParams('model=c1&page=2'));
	assert.equal(query.model, 'c1');
	assert.equal(agentsQueryString(query), 'model=c1&page=2');
	assert.ok(isFiltered(query));
	assert.ok(!showsObserved(query));
	assert.ok(showsObserved(parseAgentsQuery(new URLSearchParams())));
});

test('a run whose change waits says so, and one that failed says that first', async () => {
	const { outcomeBadge } = await import('./format.ts');
	const run = { status: 'succeeded', outcome: 'partial', waits_for_approval: true } as const;
	assert.equal(outcomeBadge(run).label, 'Waiting for approval');
	assert.equal(outcomeBadge({ ...run, waits_for_approval: false }).label, 'Partly done');
	assert.equal(outcomeBadge({ ...run, status: 'failed', outcome: '' }).label, 'Failed');
});

test('the model an agent runs on is named when it may not have what tools return', () => {
	const near = { id: 'near', name: 'Near', location: 'local' };
	const far = { id: 'far', name: 'Far', location: 'external' };
	const models = {
		connections: [near, far],
		defaultId: 'far',
		known: true
	} as unknown as Parameters<typeof heldModel>[0];
	const none = { connections: [], defaultId: '', known: false };
	assert.equal(heldModel(models, '', ['far'], undefined)?.name, 'Far');
	assert.equal(heldModel(models, 'near', ['far'], { name: 'Far' }), undefined);
	assert.equal(heldModel(models, '', [], undefined), undefined);
	assert.equal(heldModel(none, '', ['far'], { name: 'Far' })?.name, 'Far');
	assert.equal(heldModel(none, 'gone', ['far'], { name: 'Far' }), undefined);
});

test('an agent reads what Marmot cannot trace when a tool, an alert or a failed run tells it something', () => {
	const on = (kind: string, result = '') => {
		const draft = emptyDraft();
		return {
			...draft,
			when: 'event' as const,
			on: { ...draft.on, kind, result } as typeof draft.on
		};
	};
	assert.equal(readsUntraced(emptyDraft()), false);
	assert.equal(readsUntraced(on('alert')), true);
	assert.equal(readsUntraced(on('catalogue')), false);
	assert.equal(readsUntraced(on('pipelines')), true);
	assert.equal(readsUntraced(on('pipelines', 'succeeded')), false);
	assert.equal(readsUntraced({ ...on('alert'), when: 'manual' }), false);
	const reads = [{ risk: 0 }] as unknown as ReturnType<typeof emptyDraft>['actions'];
	assert.equal(readsUntraced({ ...emptyDraft(), actions: reads }), true);
});
