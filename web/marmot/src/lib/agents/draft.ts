import { m } from '#lib/paraglide/messages.js';
import { formatNumber } from '#lib/utils/format.ts';
import { alertProviderName } from './events.ts';
import { limitLabel } from './format.ts';
import { clockNow, fromZoneInput, ownZone, toZoneInput } from './zones.ts';
import {
	GENERIC_WEBHOOK,
	LIMIT_KEYS,
	WEBHOOK_EVENT,
	type ActionBinding,
	type AlertLabelMatcher,
	type Concurrency,
	type EventFilters,
	type EventSource,
	type LimitKey,
	type ParamNarrowing,
	type Repeat,
	type ReportsTo,
	type SourceKind,
	type SwitchOn,
	type Agent,
	type AgentApprover,
	type AgentCapabilities,
	type AgentDraftProposal,
	type AgentInput,
	type AgentLimits,
	type AgentTrigger
} from './api.ts';

// The editor's working copy of an agent. Every field is what its control holds (text for numbers, a time on the schedule's clock for run_at), and inputFromDraft turns the whole thing into the request body.

/** When an agent runs, as the form offers it: only when someone runs it, on a schedule (once or repeating), or when something happens. */
export type WhenMode = 'manual' | 'schedule' | 'event';

/** A schedule runs once at a time, or repeats. */
export type ScheduleKind = 'once' | 'repeat';

/** How often a repeating schedule runs; custom means the cron expression is written out. */
export type Every = 'hour' | 'day' | 'weekday' | 'week' | 'month' | 'custom';

/** One parameter's narrowing as its controls hold it: chosen values, and bounds as text. */
export interface DraftNarrowing {
	values: string[];
	min: string;
	max: string;
}

/** One action the agent may use, as the form holds it. */
export interface DraftBinding {
	source: string;
	action: string;
	/** 0 is no approval, where the risk and the runner allow it. */
	approvals: number;
	/** Who approves a change. */
	approvers: AgentApprover[];
	anyTarget: boolean;
	params: Record<string, DraftNarrowing>;
	/** What the manifest said when the agent was saved or the action was added, for showing it. */
	risk: number;
	reversibility: string;
	title: string;
	/** Not saved: why the model proposed it. */
	reason?: string;
	/** Not saved: the model marked it as sending the result somewhere. */
	deliversResults?: boolean;
	/** Not saved: the source's plugin, for its logo, when the draft said. */
	plugin?: string;
}

/** Which events start the agent, as the form holds them. */
export interface DraftEvent {
	kind: SourceKind | '';
	/** The plugin or alerting system. */
	plugin: string;
	events: string[];
	/** Runner sources or alert sources by name; empty is any. */
	sources: string[];
	namespaces: string[];
	kinds: string[];
	namePrefix: string;
	matchers: AlertLabelMatcher[];
	severities: string[];
	assetTypes: string[];
	providers: string[];
	pipelines: string[];
	result: '' | 'succeeded' | 'failed';
}

export interface AgentDraft {
	/** Not on the form: a new agent is named after its prompt, and renamed from its page. */
	name: string;
	/** Not on the form; kept so a save does not drop one set through the API. */
	description: string;
	prompt: string;
	/** Not on the form: new agents start enabled, and pausing lives on the agent page. */
	enabled: boolean;
	when: WhenMode;
	scheduleKind: ScheduleKind;
	/** The time zone whose clock the times below are on, empty for UTC. */
	zone: string;
	/** Once: the time, YYYY-MM-DDTHH:MM. Empty only for a stored agent that ran as soon as it was saved. */
	runAt: string;
	/** Not on the form: the exact time a stored agent runs once, which the field shows only to the minute. */
	storedRunAt?: string;
	every: Every;
	/** Week: the day, 0 is Sunday. Month: the day of the month, 1 to 28. */
	weekDay: string;
	monthDay: string;
	/** The time of day, HH:MM. Hourly uses its minutes. */
	at: string;
	/** The cron expression when every is custom, and what an unrecognised one is kept as. */
	cron: string;
	on: DraftEvent;
	repeat: Repeat;
	/** Seconds, as text, for after_cooldown. */
	cooldown: string;
	concurrency: Concurrency;
	queueLimit: string;
	actions: DraftBinding[];
	sources: string[];
	runAs: 'me' | 'service_account';
	serviceAccountId: string;
	limits: Record<LimitKey, string>;
	/** The model connection it runs on; empty is the default for agents. */
	modelConnectionId: string;
	/** The connection that decides on its changes; empty is the one it runs on. */
	planningModelId: string;
	/** The connection that takes over when its model fails; empty is none. */
	fallbackModelId: string;
	/** The most it may spend on models in a month, in US dollars, as text. Empty is no limit. */
	monthlyLimit: string;
	/** Who is told about each run; null is the agent's owner. */
	reportsTo: ReportsTo | null;
	/** Not saved: what the server said has to be switched on first. */
	needs: SwitchOn[];
	/** Not saved: the ready-made agent about tables the draft came from, whose job is written from the tables chosen. */
	tableJob?: TableJob;
	/** Not saved: the tables that job is about, which the What to do step lets the person change. */
	tables?: { source: string; provider: string; name: string }[];
	/** The model's draft this came from, sent on create for the action log. */
	draftId?: string;
	/** Not saved: the model's one-sentence summary of the agent. */
	summary?: string;
	/** Not saved: what it does in a few plain steps, as the model put it. */
	steps?: string[];
}

/** A ready-made job about tables, written again whenever its tables change. */
export type TableJob = 'freshness' | 'stopped';

export type DraftErrors = Record<string, string>;

export const NAME_MAX = 255;
export const PROMPT_MAX = 8000;
export const COOLDOWN_MIN = 60;
export const COOLDOWN_MAX = 86400;
export const QUEUE_MAX = 50;
/** Past this many events in a minute an agent's events are held for someone to look at, as the server does. */
export const FLOOD_THRESHOLD = 50;
const DEFAULT_CRON = '0 9 * * 1';
/** Half an hour for the same cluster problem or alert, the server's own default. */
export const DEFAULT_COOLDOWN = '1800';
export const DEFAULT_QUEUE_LIMIT = '10';

/** How long the same problem waits before it starts the agent again, as the form offers it. */
export const COOLDOWN_CHOICES = ['300', '900', '1800', '3600', '21600', '86400'];

/** Dollars and cents, as the server keeps them. */
const AMOUNT = /^\d+(\.\d{1,2})?$/;
const LABEL_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,99}$/;

function blankLimits(): Record<LimitKey, string> {
	return { max_steps: '', max_queries: '', max_rows: '', max_tokens: '', timeout_seconds: '' };
}

export function emptyEvent(): DraftEvent {
	return {
		kind: '',
		plugin: '',
		events: [],
		sources: [],
		namespaces: [],
		kinds: [],
		namePrefix: '',
		matchers: [],
		severities: [],
		assetTypes: [],
		providers: [],
		pipelines: [],
		result: ''
	};
}

export function emptyDraft(): AgentDraft {
	return {
		name: '',
		description: '',
		prompt: '',
		enabled: true,
		when: 'manual',
		scheduleKind: 'repeat',
		zone: ownZone(),
		runAt: '',
		every: 'week',
		weekDay: '1',
		monthDay: '1',
		at: '09:00',
		cron: DEFAULT_CRON,
		on: emptyEvent(),
		repeat: 'every_time',
		cooldown: DEFAULT_COOLDOWN,
		concurrency: 'coalesce',
		queueLimit: DEFAULT_QUEUE_LIMIT,
		actions: [],
		sources: [],
		runAs: 'me',
		serviceAccountId: '',
		limits: blankLimits(),
		modelConnectionId: '',
		planningModelId: '',
		fallbackModelId: '',
		monthlyLimit: '',
		reportsTo: null,
		needs: []
	};
}

/** The next whole hour, as a once agent's time starts. */
export function nextHourInput(zone: string): string {
	const next = clockNow(zone);
	next.setUTCMinutes(0, 0, 0);
	next.setUTCHours(next.getUTCHours() + 1);
	return next.toISOString().slice(0, 16);
}

/** The fields of an agent the form edits. */
type AgentDefinition = Pick<
	Agent,
	| 'name'
	| 'description'
	| 'prompt'
	| 'enabled'
	| 'trigger'
	| 'run_as'
	| 'sources'
	| 'limits'
	| 'actions'
	| 'model_connection_id'
	| 'planning_model_connection_id'
	| 'fallback_model_connection_id'
	| 'monthly_budget_usd'
	| 'reports_to'
	| 'needs_switching_on'
>;

/** The draft for editing a stored agent. */
export function draftFromAgent(agent: AgentDefinition): AgentDraft {
	const draft = emptyDraft();
	const trigger = agent.trigger ?? { type: 'manual' };
	const limits = blankLimits();
	for (const key of LIMIT_KEYS) {
		const value = agent.limits?.[key];
		if (value) limits[key] = String(value);
	}
	const timed = trigger.type === 'once' || trigger.type === 'schedule';
	const zone = timed ? (trigger.time_zone ?? '') : draft.zone;
	const on = trigger.on;
	const f: EventFilters = on?.filter ?? {};
	return {
		...draft,
		name: agent.name,
		description: agent.description ?? '',
		prompt: agent.prompt,
		enabled: agent.enabled,
		when: trigger.type === 'event' ? 'event' : trigger.type === 'manual' ? 'manual' : 'schedule',
		scheduleKind: trigger.type === 'once' ? 'once' : 'repeat',
		zone,
		runAt: toZoneInput(trigger.run_at, zone),
		storedRunAt: trigger.run_at,
		...everyFromCron(trigger.cron || draft.cron),
		on: on
			? {
					kind: on.source_kind,
					plugin: on.plugin ?? '',
					events: [...(on.events ?? [])],
					sources: [...(on.sources ?? [])],
					namespaces: [...(f.namespaces ?? [])],
					kinds: [...(f.kinds ?? [])],
					namePrefix: f.name_prefix ?? '',
					matchers: (f.matchers ?? []).map((matcher) => ({ ...matcher })),
					severities: [...(f.severities ?? [])],
					assetTypes: [...(f.asset_types ?? [])],
					providers: [...(f.providers ?? [])],
					pipelines: [...(f.pipelines ?? [])],
					result: f.result ?? ''
				}
			: emptyEvent(),
		repeat: trigger.repeat ?? (trigger.cooldown_seconds ? 'after_cooldown' : 'every_time'),
		cooldown: trigger.cooldown_seconds ? String(trigger.cooldown_seconds) : DEFAULT_COOLDOWN,
		concurrency: trigger.concurrency ?? 'coalesce',
		queueLimit: trigger.queue_limit ? String(trigger.queue_limit) : DEFAULT_QUEUE_LIMIT,
		actions: (agent.actions ?? []).map(draftBinding),
		sources: [...(agent.sources ?? [])],
		runAs: agent.run_as?.type === 'service_account' ? 'service_account' : 'me',
		serviceAccountId: agent.run_as?.type === 'service_account' ? agent.run_as.id : '',
		limits,
		modelConnectionId: agent.model_connection_id ?? '',
		planningModelId: agent.planning_model_connection_id ?? '',
		fallbackModelId: agent.fallback_model_connection_id ?? '',
		monthlyLimit: agent.monthly_budget_usd?.toString() ?? '',
		reportsTo: agent.reports_to ?? null,
		needs: agent.needs_switching_on ?? []
	};
}

/** The form's copy of an agent the model proposed: every part filled in, each binding with its reason. */
export function draftFromProposal(proposal: AgentDraftProposal): AgentDraft {
	const proposed = [...proposal.writes, ...proposal.reads];
	const draft = draftFromAgent({
		name: proposal.name,
		prompt: proposal.prompt,
		enabled: true,
		trigger: proposal.trigger,
		actions: proposed.map((a) => a.binding),
		model_connection_id: proposal.model_connection_id,
		reports_to: proposal.reports_to,
		needs_switching_on: proposal.needs_switching_on
	});
	draft.actions = draft.actions.map((binding, i) => ({
		...binding,
		reason: proposed[i].reason,
		deliversResults: proposed[i].delivers_results,
		plugin: proposed[i].plugin || binding.plugin
	}));
	draft.draftId = proposal.id;
	draft.summary = proposal.summary || undefined;
	draft.steps = proposal.steps?.length ? [...proposal.steps] : undefined;
	return draft;
}

const TIME = /^([01]\d|2[0-3]):([0-5]\d)$/;

/** The cron expression a schedule in words stands for. */
export function cronFor(
	draft: Pick<AgentDraft, 'every' | 'at' | 'cron' | 'weekDay' | 'monthDay'>
): string {
	if (draft.every === 'custom') return draft.cron.trim().split(/\s+/).join(' ');
	const [, hour = '9', minute = '0'] = TIME.exec(draft.at) ?? [];
	const h = String(Number(hour));
	const mm = String(Number(minute));
	switch (draft.every) {
		case 'hour':
			return `${mm} * * * *`;
		case 'day':
			return `${mm} ${h} * * *`;
		case 'weekday':
			return `${mm} ${h} * * 1-5`;
		case 'month':
			return `${mm} ${h} ${draft.monthDay} * *`;
		default:
			return `${mm} ${h} * * ${draft.weekDay}`;
	}
}

/** A stored cron expression read back into words, or kept as custom when the words cannot say it. */
export function everyFromCron(
	cron: string
): Pick<AgentDraft, 'every' | 'at' | 'cron' | 'weekDay' | 'monthDay'> {
	const fields = cron.trim().split(/\s+/);
	const pad = (n: string) => n.padStart(2, '0');
	const out = { at: '09:00', cron, weekDay: '1', monthDay: '1' };
	if (fields.length === 5 && /^\d+$/.test(fields[0]) && fields[3] === '*') {
		const [minute, hour, dom, , dow] = fields;
		if (hour === '*' && dom === '*' && dow === '*' && Number(minute) < 60)
			return { ...out, every: 'hour', at: `00:${pad(minute)}` };
		if (/^\d+$/.test(hour) && Number(hour) < 24 && Number(minute) < 60) {
			const at = `${pad(hour)}:${pad(minute)}`;
			if (dom === '*' && dow === '*') return { ...out, every: 'day', at };
			if (dom === '*' && dow === '1-5') return { ...out, every: 'weekday', at };
			if (dom === '*' && /^[0-6]$/.test(dow)) return { ...out, every: 'week', at, weekDay: dow };
			if (dow === '*' && /^\d+$/.test(dom) && Number(dom) >= 1 && Number(dom) <= 28)
				return { ...out, every: 'month', at, monthDay: String(Number(dom)) };
		}
	}
	return { ...out, every: 'custom' };
}

/** A stored binding as the form holds it. */
export function draftBinding(binding: ActionBinding): DraftBinding {
	const params: Record<string, DraftNarrowing> = {};
	for (const [name, narrowing] of Object.entries(binding.params ?? {})) {
		params[name] = {
			values: [...(narrowing.values ?? [])],
			min: narrowing.min === undefined ? '' : String(narrowing.min),
			max: narrowing.max === undefined ? '' : String(narrowing.max)
		};
	}
	return {
		source: binding.source,
		action: binding.action,
		approvals: binding.approvals ?? 0,
		approvers: [...(binding.approvers ?? [])],
		anyTarget: !!binding.any_target,
		params,
		risk: binding.risk ?? 0,
		reversibility: binding.reversibility ?? '',
		title: binding.title ?? '',
		plugin: binding.provider || undefined
	};
}

function bindingFromDraft(binding: DraftBinding): ActionBinding {
	const params: Record<string, ParamNarrowing> = {};
	for (const [name, narrowing] of Object.entries(binding.params)) {
		const out: ParamNarrowing = {};
		const values = narrowing.values.map((v) => v.trim()).filter(Boolean);
		if (values.length) out.values = values;
		const min = wholeNumber(narrowing.min, true);
		const max = wholeNumber(narrowing.max, true);
		if (min !== null) out.min = min;
		if (max !== null) out.max = max;
		if (Object.keys(out).length) params[name] = out;
	}
	return {
		source: binding.source,
		action: binding.action,
		...(Object.keys(params).length ? { params } : {}),
		// A read never needs approval, whatever the form held
		approvals: binding.risk > 0 ? binding.approvals : 0,
		...(binding.risk > 0
			? { approvers: binding.approvers.map(({ type, id }) => ({ type, id })) }
			: {}),
		any_target: binding.anyTarget
	};
}

/** Chooses where events come from, starting the questions about repeats at what suits it: cluster problems and alerts repeat while they last, Marmot's own events are each a change of their own. */
export function chooseSource(draft: AgentDraft, kind: SourceKind, plugin = '') {
	if (draft.on.kind === kind && draft.on.plugin === plugin) return;
	draft.on = { ...emptyEvent(), kind, plugin };
	if (kind === 'pipelines') draft.on.events = ['ingestion.finished'];
	if (kind === 'alert')
		draft.on.events = [plugin === GENERIC_WEBHOOK ? WEBHOOK_EVENT : 'alert.firing'];
	draft.repeat =
		kind === 'plugin' || (kind === 'alert' && plugin !== GENERIC_WEBHOOK)
			? 'after_cooldown'
			: 'every_time';
	draft.cooldown = DEFAULT_COOLDOWN;
	draft.concurrency = 'coalesce';
	draft.queueLimit = DEFAULT_QUEUE_LIMIT;
}

/** Switches how an agent runs; a once schedule starts at the next whole hour. */
export function setWhen(draft: AgentDraft, when: WhenMode) {
	draft.when = when;
	if (when === 'schedule' && draft.scheduleKind === 'once' && !draft.runAt)
		draft.runAt = nextHourInput(draft.zone);
}

export function setScheduleKind(draft: AgentDraft, kind: ScheduleKind) {
	draft.scheduleKind = kind;
	if (kind === 'once' && !draft.runAt) draft.runAt = nextHourInput(draft.zone);
}

function wholeNumber(text: string, signed = false): number | null {
	const trimmed = text.trim();
	if (!(signed ? /^-?\d+$/ : /^\d+$/).test(trimmed)) return null;
	const value = Number(trimmed);
	return Number.isSafeInteger(value) ? value : null;
}

/** Whether every run is told something Marmot can't trace, such as what a tool returned or an alert said. */
export function readsUntraced(draft: AgentDraft): boolean {
	const { kind, result } = draft.on;
	return (
		(draft.when === 'event' &&
			(kind === 'alert' ||
				kind === 'plugin' ||
				(kind === 'pipelines' && result !== 'succeeded'))) ||
		draft.actions.some((a) => a.risk === 0)
	);
}

/**
 * What the form can tell is wrong before asking the server, keyed by field. The server validates
 * again and its answer is shown as it comes.
 */
export function validateDraft(
	draft: AgentDraft,
	capabilities: AgentCapabilities | null,
	sources: EventSource[] | null = null,
	defaultModelId = ''
): DraftErrors {
	const errors: DraftErrors = {};
	if (draft.name.trim().length > NAME_MAX)
		errors.name = m.agents_error_name_too_long({ max: NAME_MAX });

	if (draft.tableJob && !draft.tables?.length) errors.tables = m.agents_error_tables_required();
	if (!draft.prompt.trim()) errors.prompt = m.agents_error_prompt_required();
	else if (draft.prompt.length > PROMPT_MAX)
		errors.prompt = m.agents_error_prompt_too_long({ max: formatNumber(PROMPT_MAX) });

	if (draft.when === 'schedule' && draft.scheduleKind === 'once') {
		if (draft.runAt && !fromZoneInput(draft.runAt, draft.zone))
			errors.runAt = m.agents_error_run_at();
	}
	if (draft.when === 'schedule' && draft.scheduleKind === 'repeat') {
		if (draft.every === 'custom') {
			const fields = draft.cron.trim().split(/\s+/).filter(Boolean);
			if (fields.length === 0) errors.cron = m.agents_error_cron_required();
			else if (fields.length !== 5) errors.cron = m.agents_error_cron_fields();
		} else if (draft.every !== 'hour' && !TIME.test(draft.at)) {
			errors.at = m.agents_error_time();
		}
	}
	if (draft.when === 'event') {
		const on = draft.on;
		const alerting =
			on.kind === 'alert'
				? sources?.find((s) => s.kind === 'alert' && s.plugin === on.plugin)
				: null;
		if (!on.kind) errors['on.kind'] = m.agents_error_source_required();
		else if (alerting && !alerting.ready)
			errors['on.plugin'] = m.agents_error_alerts_not_ready({
				system: alertProviderName(on.plugin)
			});
		else if (on.events.length === 0) errors['on.events'] = m.agents_error_events_required();
		on.matchers.forEach((matcher, i) => {
			if (!LABEL_NAME.test(matcher.name.trim()))
				errors[`on.matchers.${i}`] = m.agents_error_matcher_label();
		});
		if (draft.repeat === 'after_cooldown') {
			const cooldown = wholeNumber(draft.cooldown);
			if (cooldown === null || cooldown < COOLDOWN_MIN || cooldown > COOLDOWN_MAX)
				errors.cooldown = m.agents_error_cooldown_range();
		}
		if (draft.concurrency === 'queue') {
			const limit = wholeNumber(draft.queueLimit);
			if (limit === null || limit < 1 || limit > QUEUE_MAX)
				errors.queueLimit = m.agents_error_queue_limit({ max: QUEUE_MAX });
		}
	}
	draft.actions.forEach((binding, i) => {
		for (const [name, narrowing] of Object.entries(binding.params)) {
			const min = narrowing.min.trim() ? wholeNumber(narrowing.min, true) : null;
			const max = narrowing.max.trim() ? wholeNumber(narrowing.max, true) : null;
			if ((narrowing.min.trim() && min === null) || (narrowing.max.trim() && max === null))
				errors[`actions.${i}.${name}`] = m.agents_error_narrow_number();
			else if (min !== null && max !== null && min > max)
				errors[`actions.${i}.${name}`] = m.agents_error_narrow_order();
		}
	});

	if (draft.runAs === 'service_account' && !draft.serviceAccountId) {
		errors.serviceAccountId = m.agents_error_service_account_required();
	}

	const limit = draft.monthlyLimit.trim();
	if (limit && !(AMOUNT.test(limit) && Number(limit) > 0))
		errors.monthlyLimit = m.agents_limit_error();
	if (
		draft.fallbackModelId &&
		draft.fallbackModelId === (draft.modelConnectionId || defaultModelId)
	)
		errors.fallbackModel = m.agents_fallback_model_same();

	for (const key of LIMIT_KEYS) {
		const text = draft.limits[key].trim();
		if (!text) continue;
		const value = wholeNumber(text);
		const ceiling = capabilities?.ceilings?.[key] ?? 0;
		if (value === null || value < 1) {
			errors[`limits.${key}`] = m.agents_error_limit_number({ label: limitLabel(key) });
		} else if (ceiling > 0 && value > ceiling) {
			errors[`limits.${key}`] = m.agents_error_limit_ceiling({
				max: formatNumber(ceiling)
			});
		}
	}

	return errors;
}

function filtersFromDraft(on: DraftEvent): EventFilters {
	const list = (values: string[]) => values.map((v) => v.trim()).filter(Boolean);
	switch (on.kind) {
		case 'catalogue':
			return { asset_types: list(on.assetTypes), providers: list(on.providers) };
		case 'pipelines':
			return { pipelines: list(on.pipelines), result: on.result };
		case 'plugin':
			return {
				namespaces: list(on.namespaces),
				kinds: list(on.kinds),
				name_prefix: on.namePrefix.trim()
			};
		case 'alert':
			return {
				matchers: on.matchers.map((matcher) => ({
					name: matcher.name.trim(),
					op: matcher.op,
					value: matcher.value
				})),
				severities: list(on.severities)
			};
		default:
			return {};
	}
}

export function triggerFromDraft(draft: AgentDraft): AgentTrigger {
	switch (draft.when) {
		case 'manual':
			return { type: 'manual' };
		case 'schedule': {
			const time_zone = draft.zone || undefined;
			if (draft.scheduleKind === 'repeat')
				return { type: 'schedule', cron: cronFor(draft), time_zone };
			// The server knows a run it has had by its exact time, so one nobody changed goes back as it came
			const kept = !!draft.runAt && draft.runAt === toZoneInput(draft.storedRunAt, draft.zone);
			const runAt = kept ? draft.storedRunAt : fromZoneInput(draft.runAt, draft.zone);
			return runAt ? { type: 'once', run_at: runAt, time_zone } : { type: 'once' };
		}
		default: {
			const on = draft.on;
			const ranged = on.kind === 'plugin' || on.kind === 'alert';
			return {
				type: 'event',
				on: {
					source_kind: on.kind as SourceKind,
					...(ranged ? { plugin: on.plugin } : {}),
					events: [...on.events],
					sources: ranged ? [...on.sources] : [],
					filter: filtersFromDraft(on)
				},
				repeat: draft.repeat,
				...(draft.repeat === 'after_cooldown'
					? { cooldown_seconds: wholeNumber(draft.cooldown) ?? undefined }
					: {}),
				concurrency: draft.concurrency,
				queue_limit: wholeNumber(draft.queueLimit) ?? undefined
			};
		}
	}
}

/** Whether a first run may start as the agent is saved: it needs no event, everything it may change waits for approval, and its result goes to people rather than into a channel, where it would be posted at once. */
export const firstRunIsSafe = (
	draft: Pick<AgentDraft, 'when' | 'actions'>,
	reportsTo: Pick<ReportsTo, 'type'> | null | undefined
): boolean =>
	draft.when !== 'event' &&
	reportsTo?.type !== 'channel' &&
	draft.actions.every((b) => b.risk === 0 || b.approvals > 0);

/** Whether an agent posts what others send Marmot to a chat channel, which is said wherever it can be saved. The server decides by the same rule. */
export function postsReceived(
	trigger: AgentTrigger,
	reportsTo: Pick<ReportsTo, 'type'> | null | undefined
): boolean {
	const on = trigger.type === 'event' ? trigger.on : undefined;
	if (reportsTo?.type !== 'channel' || !on || on.source_kind === 'catalogue') return false;
	return on.source_kind !== 'pipelines' || on.filter?.result !== 'succeeded';
}

/** The request body for POST and PUT. A limit left blank is left out, which means the instance default. */
export function inputFromDraft(draft: AgentDraft): AgentInput {
	const limits: AgentLimits = {};
	for (const key of LIMIT_KEYS) {
		const value = wholeNumber(draft.limits[key]);
		if (value) limits[key] = value;
	}
	return {
		// Left empty, the server names the agent after its prompt
		name: draft.name.trim(),
		description: draft.description.trim(),
		prompt: draft.prompt,
		enabled: draft.enabled,
		trigger: triggerFromDraft(draft),
		...(draft.runAs === 'service_account' && draft.serviceAccountId
			? { run_as_service_account_id: draft.serviceAccountId }
			: {}),
		sources: [...draft.sources],
		limits,
		...(draft.modelConnectionId ? { model_connection_id: draft.modelConnectionId } : {}),
		...(draft.planningModelId ? { planning_model_connection_id: draft.planningModelId } : {}),
		...(draft.fallbackModelId ? { fallback_model_connection_id: draft.fallbackModelId } : {}),
		...(draft.monthlyLimit.trim() ? { monthly_budget_usd: Number(draft.monthlyLimit) } : {}),
		...(draft.reportsTo
			? { reports_to: { type: draft.reportsTo.type, id: draft.reportsTo.id } }
			: {}),
		// The form says so above its Save button
		...(postsReceived(triggerFromDraft(draft), draft.reportsTo) ? { posts_received: true } : {}),
		actions: draft.actions.map(bindingFromDraft),
		...(draft.draftId ? { draft_id: draft.draftId } : {})
	};
}

/** The parts of an agent, in the order the flow and the editor show them. */
export type AgentPart = 'when' | 'what' | 'may' | 'name' | 'model' | 'results';

/**
 * Where the form shows a field the server refused, by the form's own key, or empty for one it has no
 * place for. The server's message is already a sentence for the person.
 */
export function draftErrorKey(field: string): string {
	const action = /^actions\[(\d+)\](\.approvers)?/.exec(field);
	if (action) return `actions.${action[1]}${action[2] ?? ''}`;
	const matcher = /^trigger\.on\.filter\.matchers\[(\d+)\]/.exec(field);
	if (matcher) return `on.matchers.${matcher[1]}`;
	switch (field) {
		case 'name':
		case 'prompt':
			return field;
		case 'trigger.on.plugin':
		case 'trigger.on.sources':
		case 'trigger.on.events':
			return field.slice('trigger.'.length);
		case 'trigger.on':
		case 'trigger.on.source_kind':
			return 'on.kind';
		case 'trigger.events':
			return 'on.events';
		case 'trigger.cron':
			return 'cron';
		case 'trigger.time_zone':
			return 'at';
		case 'trigger.run_at':
			return 'runAt';
		case 'trigger.repeat':
		case 'trigger.cooldown_seconds':
			return 'cooldown';
		case 'model_connection_id':
			return 'model';
		case 'planning_model_connection_id':
			return 'planningModel';
		case 'fallback_model_connection_id':
			return 'fallbackModel';
		case 'monthly_budget_usd':
			return 'monthlyLimit';
		case 'reports_to':
		case 'reports_to.type':
		case 'reports_to.id':
			return 'reportsTo';
		case 'trigger.concurrency':
		case 'trigger.queue_limit':
			return 'queueLimit';
		case 'trigger':
		case 'trigger.type':
			return 'on.kind';
		default:
			return field.startsWith('trigger.on.') ? 'on.plugin' : '';
	}
}

/** The server's message as a sentence: some are only the end of one, such as "is required", which the field beside it starts. */
export function sentence(message: string): string {
	return message.charAt(0).toUpperCase() + message.slice(1);
}

/** What the server refused: each message at the form's own field, and those it has no place for as lines that name theirs, so none is lost. */
export function draftErrorsFrom(fields: { field: string; message: string }[]): {
	errors: DraftErrors;
	rest: string[];
} {
	const errors: DraftErrors = {};
	const rest: string[] = [];
	for (const f of fields) {
		const key = draftErrorKey(f.field);
		if (!key) rest.push(f.field ? `${f.field}: ${f.message}` : sentence(f.message));
		else if (!errors[key]) errors[key] = sentence(f.message);
	}
	return { errors, rest };
}

/** Which part a validation error belongs to, so the flow can stop on it and the editor can open it. */
export function partOf(key: string): AgentPart {
	if (key === 'prompt' || key === 'tables') return 'what';
	if (key.startsWith('actions.')) return 'may';
	if (key === 'reportsTo') return 'results';
	if (key === 'name' || key === 'model') return key;
	if (['planningModel', 'fallbackModel', 'monthlyLimit'].includes(key)) return 'model';
	return 'when';
}

/** What to open so every problem is on screen: the steps that have one, and whether More settings does. */
export function openForErrors(
	errors: DraftErrors,
	actions: Pick<DraftBinding, 'risk'>[]
): { steps: ('when' | 'reads' | 'changes')[]; more: boolean } {
	const steps = new Set<'when' | 'reads' | 'changes'>();
	let more = false;
	for (const key of Object.keys(errors)) {
		const part = partOf(key);
		if (part === 'when') steps.add('when');
		else if (part === 'model' || part === 'results') more = true;
		else if (part === 'may')
			steps.add((actions[Number(key.split('.')[1])]?.risk ?? 1) > 0 ? 'changes' : 'reads');
	}
	return { steps: [...steps], more };
}

/** The errors that belong to one part. */
export function errorsIn(errors: DraftErrors, part: AgentPart): DraftErrors {
	return Object.fromEntries(Object.entries(errors).filter(([key]) => partOf(key) === part));
}
