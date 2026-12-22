import { m } from '#lib/paraglide/messages.js';
import { formatList } from '#lib/utils/format.ts';
import {
	DEFAULT_COOLDOWN,
	type Every,
	emptyDraft,
	emptyEvent,
	type DraftBinding,
	type TableJob,
	type AgentDraft
} from './draft';
import { blockedReason, lookupAction, minApprovals } from './tools';
import type { RunnerSource } from './served';
import { tableNames, type AgentTable } from './tables';
import { type Starter } from './starters';
import type { ActionSpec, EventSource } from './api';

// Ready-made agents the New agent flow offers before its first step. Each fills every step, so choosing one lands on Check with nothing left to decide but the name, or on the one step that still needs a choice only the person can make. Each is offered only when everything it needs is there: a runner that reports cluster problems or offers Flux, GitHub, Grafana or chat tools, tables the person may query, pipelines, catalogue events they may see. Each says what it does in a trigger-first sentence for the page and an action-only line for the list, and which plugins it uses. Each job asks only for what the agent's tools can do: read the catalogue (names, descriptions, tags and columns, but no lineage), run read-only queries, read recent pipeline runs and, on a cluster, observe and propose through its bindings.

export type BlueprintId =
	| 'alert_cause_rollback'
	| 'alert_explain'
	| 'alert_pull_request'
	| 'crash_loop_pull_request'
	| 'restart_crash_looping'
	| 'flux_fix_pull_request'
	| 'rollout_stalled'
	| 'cronjob_failing'
	| 'pr_tables'
	| 'pull_requests_weekly'
	| 'run_fails_chat'
	| 'run_fails_explain'
	| 'schema_changes'
	| 'errors_morning'
	| 'cluster_morning'
	| 'stale_pull_requests'
	| 'shipped_friday'
	| 'undocumented_tables'
	| 'table_freshness'
	| 'table_stopped'
	| 'channel_report';

export interface Blueprint extends Starter {
	id: BlueprintId;
	/** What an agent made from it is called until the person renames it. */
	title: string;
	/** The whole agent as one sentence, trigger first, for the page. */
	sentence: string;
	/** Whether it may propose changes, or only reads. */
	changes: boolean;
	/** Set when the trigger still needs a choice only the person can make, such as which alert source, so choosing it opens When rather than the check. */
	needsWhen?: boolean;
	/** Set when the job still names something only the person knows, such as the channel to post to, so choosing it opens What to do. */
	needsWhat?: boolean;
	draft: AgentDraft;
}

/** What blueprints are built from: what the instance offers, and each served source's plugin for the logos. */
export interface BlueprintContext {
	sources: EventSource[];
	runners: RunnerSource[];
	tables: AgentTable[];
	/** Each served source's plugin, by source name. */
	plugins?: Record<string, string>;
}

const CLUSTER_TRIGGER = 'workload_unhealthy';
const CLUSTER_EVENT = 'workload_unhealthy/crash_looping';
const RESTART_ACTION = 'rollout_restart';
const SCHEMA_EVENT = 'asset.schema_changed';
const FLUX_TRIGGER = 'resource_not_ready';
const FLUX_KIND = 'helmrelease';
// Tools named by what they do, so a runner is recognised by its manifest whichever source name it serves under
const FLUX_READS = ['flux_status', 'workload_status', 'pod_logs', 'recent_events'];
const REPO_READS = ['read_file', 'list_files'];
const K8S_READS = ['workload_status', 'pod_logs', 'recent_events'];
const COMMENT_ON_PULL_REQUEST = 'comment_on_pull_request';
const ROLLOUT_UNDO = 'rollout_undo';
const SUSPEND_CRONJOB = 'suspend_cronjob';
const QUERY_LOGS = 'query_logs';
const PIPELINE_EVENT = 'ingestion.finished';
/** The stand-in the lists use for the catalogue, which has no plugin logo of its own. */
export const CATALOGUE = 'catalogue';
const OPEN_PULL_REQUEST = 'open_pull_request';
const PULL_REQUEST_READS = ['list_pull_requests', 'read_pull_request'];
const OBSERVABILITY_READS = ['query_metrics', 'query_logs', 'list_alerts'];
/** The Discord and Slack plugins' report tool, which posts an agent's result to a channel. */
const POST_REPORT = 'post_report';
const ALERT_EVENT = 'alert.firing';
/** Grafana first: its alerts sit beside the metrics and logs the agent reads. */
const ALERT_PROVIDERS = ['grafana', 'alertmanager', 'datadog'];
/** How many of the busiest tables a freshness check starts with; What to do lets the person change them. */
const FRESHNESS_TABLES = 2;

/** The job a ready-made agent about tables asks for, naming the tables chosen. */
export function tableJobPrompt(
	job: TableJob,
	tables: Pick<AgentTable, 'source' | 'name'>[]
): string {
	const names = formatList(tableNames(tables));
	return job === 'freshness'
		? m.agents_blueprint_freshness_prompt({ tables: names })
		: m.agents_blueprint_stopped_prompt({ tables: names });
}

/** A runner's actions the agent may be bound to: in its manifest and allowed by its own policy. */
function usable(runner: RunnerSource): ActionSpec[] {
	const policy = runner.report.report?.policy;
	return (runner.report.report?.manifest ?? []).filter((spec) => !blockedReason(spec, policy));
}

/** The first connected runner offering every one of these actions. */
function runnerOffering(runners: RunnerSource[], needed: string[]): RunnerSource | undefined {
	return runners.find(
		(r) =>
			r.report.connected && needed.every((name) => usable(r).some((spec) => spec.name === name))
	);
}

function bind(runner: RunnerSource, spec: ActionSpec, anyTarget = false): DraftBinding {
	const rule = lookupAction(runner.report.report, spec.name).rule;
	return {
		source: runner.source,
		action: spec.name,
		// A ready-made change always waits for approval; the person can choose otherwise
		approvals:
			spec.risk > 0
				? Math.max(1, minApprovals(spec.risk, spec.reversibility, rule?.approvals ?? 1))
				: 0,
		// The pipeline's owner or an administrator, until the person names someone
		approvers: [],
		anyTarget,
		params: {},
		risk: spec.risk,
		reversibility: spec.reversibility,
		title: spec.title ?? ''
	};
}

/** Bindings for whichever of these actions the runner offers. */
function bindAll(runner: RunnerSource, names: string[], anyTarget = false): DraftBinding[] {
	return usable(runner)
		.filter((spec) => names.includes(spec.name))
		.map((spec) => bind(runner, spec, anyTarget));
}

/** Whether a Kubernetes runner's policy sends this trigger, and the condition where one is named. */
function sendsTrigger(sources: EventSource[], trigger: string, condition = ''): boolean {
	const k8s = sources.find((s) => s.kind === 'plugin' && s.plugin === 'kubernetes');
	const spec = k8s?.events.find((e) => e.name === trigger);
	// A trigger that is only switched off can still start an agent, which waits until someone switches it on
	if (spec?.switched_on === false) return true;
	if (!spec?.allowed || !k8s?.instances.some((i) => i.connected)) return false;
	return (
		!condition ||
		!spec.conditions?.length ||
		!!spec.conditions.find((c) => c.name === condition)?.allowed
	);
}

/** Each plugin once, dropping any a source did not name. */
function uniq(list: (string | undefined)[]): string[] {
	return [...new Set(list.filter((p): p is string => !!p))];
}

/** An agent started by a Kubernetes trigger, repeating while the problem lasts. */
function clusterDraft(
	prompt: string,
	events: string[],
	actions: DraftBinding[],
	kinds: string[] = []
) {
	return {
		...emptyDraft(),
		prompt,
		when: 'event' as const,
		on: { ...emptyEvent(), kind: 'plugin' as const, plugin: 'kubernetes', events, kinds },
		repeat: 'after_cooldown' as const,
		cooldown: DEFAULT_COOLDOWN,
		actions
	};
}

/** An agent started by an alert, repeating while it lasts. */
function alertDraft(prompt: string, provider: string, actions: DraftBinding[]): AgentDraft {
	return {
		...emptyDraft(),
		prompt,
		when: 'event',
		on: provider
			? { ...emptyEvent(), kind: 'alert', plugin: provider, events: [ALERT_EVENT] }
			: emptyEvent(),
		repeat: 'after_cooldown',
		cooldown: DEFAULT_COOLDOWN,
		actions
	};
}

/** An agent that runs on a schedule; weekDay is 0 for Sunday. */
function scheduleDraft(
	prompt: string,
	every: Every,
	at: string,
	actions: DraftBinding[] = [],
	weekDay = '1'
): AgentDraft {
	return {
		...emptyDraft(),
		prompt,
		when: 'schedule',
		scheduleKind: 'repeat',
		every,
		weekDay,
		at,
		actions
	};
}

/** The first connected runner offering a chat report tool, with the plugin it serves. */
function chatOf(ctx: BlueprintContext): { runner: RunnerSource; plugin: string } | undefined {
	const runner = runnerOffering(ctx.runners, [POST_REPORT]);
	return runner ? { runner, plugin: ctx.plugins?.[runner.source] ?? '' } : undefined;
}

function clusterBlueprints(ctx: BlueprintContext): Blueprint[] {
	const { sources, runners } = ctx;
	const out: Blueprint[] = [];
	const chat = chatOf(ctx);
	const github = runnerOffering(runners, [...PULL_REQUEST_READS, COMMENT_ON_PULL_REQUEST]);
	// Picked by its Kubernetes tools, since a GitHub or Grafana runner reports a manifest too
	const crashing = sendsTrigger(sources, CLUSTER_TRIGGER, 'crash_looping');
	const watcher = runnerOffering(runners, ['workload_status']);
	const restarter = runnerOffering(runners, [RESTART_ACTION]);
	// A crash loop is traced to the change that shipped it, which needs the workload's status and a repository to read and comment in
	if (crashing && watcher && github) {
		out.push({
			id: 'crash_loop_pull_request',
			title: m.agents_blueprint_crash_pr_title(),
			sentence: m.agents_blueprint_crash_pr_sentence(),
			short: m.agents_blueprint_crash_pr_short(),
			group: 'pods_and_releases',
			uses: ['kubernetes', 'github'],
			changes: true,
			draft: clusterDraft(
				m.agents_blueprint_crash_pr_prompt(),
				[CLUSTER_EVENT],
				[
					...bindAll(watcher, K8S_READS),
					...(github === watcher ? [] : bindAll(github, PULL_REQUEST_READS)),
					// The pull request is in a repository, not on the workload the event names
					...bindAll(github, [COMMENT_ON_PULL_REQUEST], true)
				]
			)
		});
	}
	// A failed release is fixed in Git, so this needs the Flux tools to diagnose it and a repository to open the fix in
	const flux = sendsTrigger(sources, FLUX_TRIGGER)
		? runnerOffering(runners, ['flux_status'])
		: undefined;
	const repo = flux ? runnerOffering(runners, [OPEN_PULL_REQUEST]) : undefined;
	if (flux && repo) {
		out.push({
			id: 'flux_fix_pull_request',
			title: m.agents_blueprint_flux_title(),
			sentence: m.agents_blueprint_flux_sentence(),
			short: m.agents_blueprint_flux_short(),
			group: 'pods_and_releases',
			uses: ['kubernetes', 'github'],
			changes: true,
			draft: clusterDraft(
				m.agents_blueprint_flux_prompt(),
				[FLUX_TRIGGER],
				[
					...bindAll(flux, FLUX_READS),
					...(repo === flux ? [] : bindAll(repo, REPO_READS)),
					// The fix lands in a repository, not on the release the event names, so the pull request may target any of the runner's repositories
					...bindAll(repo, [OPEN_PULL_REQUEST], true)
				],
				[FLUX_KIND]
			)
		});
	}
	const rollback = runnerOffering(runners, [ROLLOUT_UNDO, 'workload_status']);
	if (rollback && sendsTrigger(sources, CLUSTER_TRIGGER, 'rollout_stuck')) {
		out.push({
			id: 'rollout_stalled',
			title: m.agents_blueprint_rollout_title(),
			sentence: m.agents_blueprint_rollout_sentence(),
			short: m.agents_blueprint_rollout_short(),
			group: 'pods_and_releases',
			uses: ['kubernetes'],
			changes: true,
			draft: clusterDraft(
				m.agents_blueprint_rollout_prompt(),
				[`${CLUSTER_TRIGGER}/rollout_stuck`],
				bindAll(rollback, [...K8S_READS, ROLLOUT_UNDO])
			)
		});
	}
	const pauser = runnerOffering(runners, [SUSPEND_CRONJOB, 'workload_status']);
	if (pauser && chat && sendsTrigger(sources, CLUSTER_TRIGGER, 'job_failed')) {
		out.push({
			id: 'cronjob_failing',
			title: m.agents_blueprint_cronjob_title(),
			sentence: m.agents_blueprint_cronjob_sentence(),
			short: m.agents_blueprint_cronjob_short(),
			group: 'pods_and_releases',
			uses: uniq(['kubernetes', chat.plugin]),
			changes: true,
			needsWhat: true,
			draft: clusterDraft(
				m.agents_blueprint_cronjob_prompt(),
				[`${CLUSTER_TRIGGER}/job_failed`],
				[
					...bindAll(pauser, [...K8S_READS, SUSPEND_CRONJOB]),
					...bindAll(chat.runner, [POST_REPORT])
				]
			)
		});
	}
	const runner = crashing ? (restarter ?? watcher) : undefined;
	if (runner) {
		const actions = usable(runner)
			.filter((spec) => spec.risk === 0 || spec.name === RESTART_ACTION)
			.map((spec) => bind(runner, spec));
		out.push({
			id: 'restart_crash_looping',
			title: m.agents_blueprint_restart_title(),
			sentence: m.agents_blueprint_restart_sentence(),
			short: m.agents_blueprint_restart_short(),
			group: 'pods_and_releases',
			uses: ['kubernetes'],
			changes: actions.some((a) => a.risk > 0),
			draft: clusterDraft(m.agents_blueprint_restart_prompt(), [CLUSTER_EVENT], actions)
		});
	}
	return out;
}

function alertBlueprints(ctx: BlueprintContext): Blueprint[] {
	const { sources, runners } = ctx;
	const observer = runners.find(
		(r) => r.report.connected && usable(r).some((spec) => OBSERVABILITY_READS.includes(spec.name))
	);
	const alerting = sources
		.filter((s) => s.kind === 'alert' && ALERT_PROVIDERS.includes(s.plugin ?? ''))
		.sort((a, b) => rank(a.plugin) - rank(b.plugin));
	// Without an alerting system there is nothing for an alert to come from
	if (!observer || !alerting.length) return [];
	// An alert source already set up starts the agent; without one, When is where it is set up
	const ready = alerting.find((s) => s.ready);
	const provider = ready?.plugin ?? alerting[0]?.plugin ?? '';
	const reads = bindAll(observer, OBSERVABILITY_READS);
	const out: Blueprint[] = [];
	const chat = chatOf(ctx);
	const cluster = runnerOffering(runners, [ROLLOUT_UNDO, 'workload_status']);
	// The alert names no workload, so what the agent reads and undoes on the cluster may be any of the runner's
	if (cluster && chat) {
		out.push({
			id: 'alert_cause_rollback',
			title: m.agents_blueprint_alert_rollback_title(),
			sentence: m.agents_blueprint_alert_rollback_sentence(),
			short: m.agents_blueprint_alert_rollback_short(),
			group: 'alerts',
			uses: uniq([provider, 'grafana', 'kubernetes', chat.plugin]),
			changes: true,
			needsWhen: !ready,
			needsWhat: true,
			draft: alertDraft(m.agents_blueprint_alert_rollback_prompt(), provider, [
				...reads,
				...bindAll(cluster, [...K8S_READS, ROLLOUT_UNDO], true),
				...bindAll(chat.runner, [POST_REPORT])
			])
		});
	}
	const github = runnerOffering(runners, [...PULL_REQUEST_READS, COMMENT_ON_PULL_REQUEST]);
	if (github) {
		out.push({
			id: 'alert_pull_request',
			title: m.agents_blueprint_alert_pr_title(),
			sentence: m.agents_blueprint_alert_pr_sentence(),
			short: m.agents_blueprint_alert_pr_short(),
			group: 'alerts',
			uses: uniq([provider, 'grafana', 'github']),
			changes: true,
			needsWhen: !ready,
			draft: alertDraft(m.agents_blueprint_alert_pr_prompt(), provider, [
				...reads,
				...bindAll(github, PULL_REQUEST_READS),
				...bindAll(github, [COMMENT_ON_PULL_REQUEST], true)
			])
		});
	}
	out.push({
		id: 'alert_explain',
		title: m.agents_blueprint_alert_title(),
		sentence: m.agents_blueprint_alert_sentence(),
		short: m.agents_blueprint_alert_short(),
		group: 'alerts',
		uses: uniq([provider, 'grafana']),
		changes: false,
		needsWhen: !ready,
		draft: alertDraft(m.agents_blueprint_alert_prompt(), provider, reads)
	});
	return out;
}

function rank(provider: string | undefined): number {
	const i = ALERT_PROVIDERS.indexOf(provider ?? '');
	return i < 0 ? ALERT_PROVIDERS.length : i;
}

function codeBlueprints(ctx: BlueprintContext): Blueprint[] {
	const { runners } = ctx;
	const reader = runnerOffering(runners, PULL_REQUEST_READS);
	if (!reader) return [];
	const out: Blueprint[] = [
		{
			id: 'pr_tables',
			title: m.agents_blueprint_pr_tables_title(),
			sentence: m.agents_blueprint_pr_tables_sentence(),
			short: m.agents_blueprint_pr_tables_short(),
			group: 'pull_requests',
			uses: ['github', CATALOGUE],
			changes: false,
			draft: scheduleDraft(
				m.agents_blueprint_pr_tables_prompt(),
				'day',
				'08:00',
				bindAll(reader, PULL_REQUEST_READS)
			)
		},
		{
			id: 'pull_requests_weekly',
			title: m.agents_blueprint_pulls_title(),
			sentence: m.agents_blueprint_pulls_sentence(),
			short: m.agents_blueprint_pulls_short(),
			group: 'pull_requests',
			uses: ['github'],
			changes: false,
			draft: scheduleDraft(
				m.agents_blueprint_pulls_prompt(),
				'week',
				'09:00',
				bindAll(reader, PULL_REQUEST_READS)
			)
		},
		{
			id: 'shipped_friday',
			title: m.agents_blueprint_shipped_title(),
			sentence: m.agents_blueprint_shipped_sentence(),
			short: m.agents_blueprint_shipped_short(),
			group: 'schedules',
			uses: ['github'],
			changes: false,
			draft: scheduleDraft(
				m.agents_blueprint_shipped_prompt(),
				'week',
				'16:00',
				bindAll(reader, PULL_REQUEST_READS),
				'5'
			)
		}
	];
	const nudger = runnerOffering(runners, [...PULL_REQUEST_READS, COMMENT_ON_PULL_REQUEST]);
	if (nudger)
		out.push({
			id: 'stale_pull_requests',
			title: m.agents_blueprint_stale_title(),
			sentence: m.agents_blueprint_stale_sentence(),
			short: m.agents_blueprint_stale_short(),
			group: 'schedules',
			uses: ['github'],
			changes: true,
			draft: scheduleDraft(m.agents_blueprint_stale_prompt(), 'week', '09:00', [
				...bindAll(nudger, PULL_REQUEST_READS),
				// The pull requests are found by the agent, not named by a trigger
				...bindAll(nudger, [COMMENT_ON_PULL_REQUEST], true)
			])
		});
	return out;
}

/** Morning reports a chat channel gets: what is wrong in the cluster, and the errors that are new. */
function reportBlueprints(ctx: BlueprintContext): Blueprint[] {
	const chat = chatOf(ctx);
	if (!chat) return [];
	const out: Blueprint[] = [];
	const cluster = runnerOffering(ctx.runners, ['workload_status', 'recent_events']);
	if (cluster)
		out.push({
			id: 'cluster_morning',
			title: m.agents_blueprint_cluster_title(),
			sentence: m.agents_blueprint_cluster_sentence(),
			short: m.agents_blueprint_cluster_short(),
			group: 'schedules',
			uses: uniq(['kubernetes', chat.plugin]),
			changes: true,
			needsWhat: true,
			draft: scheduleDraft(m.agents_blueprint_cluster_prompt(), 'day', '08:00', [
				...bindAll(cluster, [...K8S_READS, 'flux_status', 'flux_list']),
				...bindAll(chat.runner, [POST_REPORT])
			])
		});
	const logs = runnerOffering(ctx.runners, [QUERY_LOGS]);
	if (logs)
		out.push({
			id: 'errors_morning',
			title: m.agents_blueprint_errors_title(),
			sentence: m.agents_blueprint_errors_sentence(),
			short: m.agents_blueprint_errors_short(),
			group: 'schedules',
			uses: uniq(['grafana', chat.plugin]),
			changes: true,
			needsWhat: true,
			draft: scheduleDraft(m.agents_blueprint_errors_prompt(), 'day', '08:00', [
				...bindAll(logs, [QUERY_LOGS, 'query_metrics']),
				...bindAll(chat.runner, [POST_REPORT])
			])
		});
	return out;
}

function tableBlueprint(job: TableJob, chosen: AgentTable[]): Blueprint {
	const tables = chosen.map(({ source, provider, name }) => ({ source, provider, name }));
	const names = formatList(tableNames(tables));
	const fresh = job === 'freshness';
	return {
		id: fresh ? 'table_freshness' : 'table_stopped',
		title: fresh
			? m.agents_blueprint_freshness_title({ tables: names })
			: m.agents_blueprint_stopped_title({ tables: names }),
		sentence: fresh
			? m.agents_blueprint_freshness_sentence({ tables: names })
			: m.agents_blueprint_stopped_sentence({ tables: names }),
		short: fresh
			? m.agents_blueprint_freshness_short({ tables: names })
			: m.agents_blueprint_stopped_short({ tables: names }),
		group: 'schedules',
		uses: uniq(tables.map((t) => t.provider)).length
			? uniq(tables.map((t) => t.provider))
			: [CATALOGUE],
		changes: false,
		draft: {
			...scheduleDraft(tableJobPrompt(job, tables), fresh ? 'weekday' : 'day', '08:00'),
			tableJob: job,
			tables
		}
	};
}

/** A daily report posted to a chat channel: the result goes out through a Discord or Slack source's report tool, which the agent is bound to, so each post is proposed and approved like any other change. */
function reportBlueprint(tables: AgentTable[], ctx: BlueprintContext): Blueprint[] {
	const chat = chatOf(ctx);
	if (!chat || !tables.length) return [];
	const chosen = tables
		.slice(0, FRESHNESS_TABLES)
		.map(({ source, provider, name }) => ({ source, provider, name }));
	return [
		{
			id: 'channel_report',
			title: m.agents_blueprint_report_title(),
			sentence: m.agents_blueprint_report_sentence(),
			short: m.agents_blueprint_report_short(),
			group: 'schedules',
			uses: uniq([chat.plugin, ...chosen.map((t) => t.provider)]),
			changes: true,
			needsWhat: true,
			draft: scheduleDraft(
				m.agents_blueprint_report_prompt({ tables: formatList(tableNames(chosen)) }),
				'weekday',
				'09:00',
				bindAll(chat.runner, [POST_REPORT])
			)
		}
	];
}

function dataBlueprints(ctx: BlueprintContext): Blueprint[] {
	const { tables } = ctx;
	if (!tables.length) return [];
	return [
		tableBlueprint('freshness', tables.slice(0, FRESHNESS_TABLES)),
		tableBlueprint('stopped', tables.slice(0, 1)),
		...reportBlueprint(tables, ctx)
	];
}

/** Whether pipelines tell agents when a run ends, which the person may see. */
function sendsRuns(sources: EventSource[]): boolean {
	return !!sources
		.find((s) => s.kind === 'pipelines')
		?.events.some((e) => e.name === PIPELINE_EVENT && e.allowed);
}

function catalogueBlueprints(ctx: BlueprintContext): Blueprint[] {
	const { sources } = ctx;
	const out: Blueprint[] = [];
	const catalogue = sources.find((s) => s.kind === 'catalogue');
	if (catalogue?.events.some((e) => e.name === SCHEMA_EVENT && e.allowed)) {
		out.push({
			id: 'schema_changes',
			title: m.agents_blueprint_schema_title(),
			sentence: m.agents_blueprint_schema_sentence(),
			short: m.agents_blueprint_schema_short(),
			group: 'runs_and_tables',
			uses: [CATALOGUE],
			changes: false,
			draft: {
				...emptyDraft(),
				prompt: m.agents_blueprint_schema_prompt(),
				when: 'event',
				on: { ...emptyEvent(), kind: 'catalogue', events: [SCHEMA_EVENT] }
			}
		});
	}
	if (sendsRuns(sources)) {
		const failed = (prompt: string, actions: DraftBinding[]): AgentDraft => ({
			...emptyDraft(),
			prompt,
			when: 'event',
			on: { ...emptyEvent(), kind: 'pipelines', events: [PIPELINE_EVENT], result: 'failed' },
			actions
		});
		const chat = chatOf(ctx);
		if (chat)
			out.push({
				id: 'run_fails_chat',
				title: m.agents_blueprint_run_chat_title(),
				sentence: m.agents_blueprint_run_chat_sentence(),
				short: m.agents_blueprint_run_chat_short(),
				group: 'runs_and_tables',
				uses: uniq([CATALOGUE, chat.plugin]),
				changes: true,
				needsWhat: true,
				draft: failed(m.agents_blueprint_run_chat_prompt(), bindAll(chat.runner, [POST_REPORT]))
			});
		out.push({
			id: 'run_fails_explain',
			title: m.agents_blueprint_run_title(),
			sentence: m.agents_blueprint_run_sentence(),
			short: m.agents_blueprint_run_short(),
			group: 'runs_and_tables',
			uses: [CATALOGUE],
			changes: false,
			draft: failed(m.agents_blueprint_run_prompt(), [])
		});
	}
	out.push({
		id: 'undocumented_tables',
		title: m.agents_blueprint_undocumented_title(),
		sentence: m.agents_blueprint_undocumented_sentence(),
		short: m.agents_blueprint_undocumented_short(),
		group: 'schedules',
		uses: [CATALOGUE],
		changes: false,
		draft: scheduleDraft(m.agents_blueprint_undocumented_prompt(), 'week', '09:00')
	});
	return out;
}

/** Every ready-made agent that can work here, each only when everything it needs is there. They come in a fixed order, the cluster and alerts first, which is the order that breaks ties between equals when the page picks its few. */
export function blueprints(
	sources: EventSource[],
	runners: RunnerSource[],
	tables: AgentTable[],
	plugins: Record<string, string> = {}
): Blueprint[] {
	const ctx: BlueprintContext = { sources, runners, tables, plugins };
	// An agent made from one is named after it, so the list reads "Explain schema changes" rather than the start of its prompt; the name can be changed on the check
	return [
		...clusterBlueprints(ctx),
		...alertBlueprints(ctx),
		...codeBlueprints(ctx),
		...reportBlueprints(ctx),
		...catalogueBlueprints(ctx),
		...dataBlueprints(ctx)
	].map((b) => ({ ...b, draft: { ...b.draft, name: b.draft.name || b.title } }));
}
