import { m } from '#lib/paraglide/messages.js';
import { providerNames } from '#lib/assetNames.ts';
import { providerLabel } from '#lib/assetrules/plain.ts';
import { GENERIC_WEBHOOK, WEBHOOK_EVENT, type EventSource, type SourceKind } from './api.ts';

// Words for where an agent's events come from and what they are. Each event is a sentence a person would say ("A workload keeps crashing"), with the identifier the runner or Marmot uses beside it for those who know it. A trigger or condition this file does not know is shown by the title its plugin gives it.

/** The name of a source: the catalogue, pipelines, a plugin or an alerting system. */
export function sourceName(kind: SourceKind | '', plugin = ''): string {
	switch (kind) {
		case 'catalogue':
			return m.agents_source_catalogue();
		case 'pipelines':
			return m.agents_source_pipelines();
		case 'alert':
			return alertProviderName(plugin);
		default:
			return pluginName(plugin);
	}
}

/** A plugin's name as people write it; one Marmot has no name for keeps its own with a capital. */
export function pluginName(plugin: string): string {
	const known = providerNames[plugin] ?? providerLabel(plugin);
	return known.charAt(0).toUpperCase() + known.slice(1);
}

export function alertProviderName(provider: string): string {
	switch (provider) {
		case 'alertmanager':
			return m.agents_provider_alertmanager();
		case 'grafana':
			return m.agents_provider_grafana();
		case 'datadog':
			return m.agents_provider_datadog();
		case GENERIC_WEBHOOK:
			return m.agents_provider_webhook();
		default:
			return provider;
	}
}

/** Whether a source is one any system can send to, whose payload has no labels, severity or object to hold an agent to. */
export function isGenericWebhook(on: { kind: SourceKind | ''; plugin?: string }): boolean {
	return on.kind === 'alert' && on.plugin === GENERIC_WEBHOOK;
}

/** The icon for a source without a provider logo. */
export function sourceIcon(kind: SourceKind | ''): string {
	switch (kind) {
		case 'catalogue':
			return 'menu-book';
		case 'pipelines':
			return 'conversion-path';
		case 'alert':
			return 'notifications';
		default:
			return 'dns';
	}
}

/** A quiet count of a source's instances: "3 clusters", "2 sources". */
export function instancesLabel(kind: SourceKind, plugin: string, count: number): string {
	const formatted = String(count);
	if (kind === 'plugin' && plugin === 'kubernetes')
		return m.agents_source_clusters({ count, formatted });
	return m.agents_source_instances({ count, formatted });
}

/** "Any cluster" or "Any source", for the chip that narrows to some of them. */
export function anyInstanceLabel(kind: SourceKind | '', plugin: string): string {
	if (kind === 'plugin' && plugin === 'kubernetes') return m.agents_only_any_cluster();
	return m.agents_only_any_source();
}

// Kubernetes' workload conditions, in the order the picker lists them, each with the reason Kubernetes itself shows
const WORKLOAD_CONDITIONS: [string, string][] = [
	['crash_looping', 'CrashLoopBackOff'],
	['image_pull_failing', 'ImagePullBackOff'],
	['rollout_stuck', 'ProgressDeadlineExceeded'],
	['config_error', 'CreateContainerConfigError'],
	['oom_killed', 'OOMKilled'],
	['not_ready', 'NotReady'],
	['unschedulable', 'FailedScheduling'],
	['replicas_unavailable', 'MinimumReplicasUnavailable'],
	['job_failed', 'BackoffLimitExceeded']
];

const PLUGIN_ORDER = ['workload_unhealthy', 'node_unhealthy', 'warning_events', 'custom_condition'];

function conditionSentence(condition: string): string {
	switch (condition) {
		case 'crash_looping':
			return m.agents_ev_crash_looping();
		case 'image_pull_failing':
			return m.agents_ev_image_pull_failing();
		case 'rollout_stuck':
			return m.agents_ev_rollout_stuck();
		case 'config_error':
			return m.agents_ev_config_error();
		case 'oom_killed':
			return m.agents_ev_oom_killed();
		case 'not_ready':
			return m.agents_ev_not_ready();
		case 'unschedulable':
			return m.agents_ev_unschedulable();
		case 'replicas_unavailable':
			return m.agents_ev_replicas_unavailable();
		case 'job_failed':
			return m.agents_ev_job_failed();
		default:
			return '';
	}
}

// Words that are written in capitals in the titles plugins give their events
const CAPITALS = /\b(?:api|ci|dag|dlq|etl|id|sla|sql|url)\b/g;

/** An identifier such as dag_run_failed the way its plugin titles it: "DAG run failed". */
function spelledOut(name: string): string {
	const words = name
		.split('/')
		.pop()!
		.replace(/[_.]+/g, ' ')
		.trim()
		.replace(CAPITALS, (word) => word.toUpperCase());
	return words ? words.charAt(0).toUpperCase() + words.slice(1) : name;
}

/** An event as a sentence. title is the plugin's own name for a trigger this file does not know, and result what an ingestion run has to come to. */
export function eventSentence(name: string, title = '', result = ''): string {
	switch (name) {
		case 'asset.created':
			return m.agents_ev_asset_created();
		case 'asset.schema_changed':
			return m.agents_ev_asset_schema_changed();
		case 'asset.updated':
			return m.agents_ev_asset_updated();
		case 'asset.deleted':
			return m.agents_ev_asset_deleted();
		case 'lineage.changed':
			return m.agents_ev_lineage_changed();
		case 'ingestion.finished':
			if (result === 'failed') return m.agents_ev_ingestion_failed();
			if (result === 'succeeded') return m.agents_ev_ingestion_succeeded();
			return m.agents_ev_ingestion_finished();
		case 'alert.firing':
			return m.agents_ev_alert_firing();
		case 'alert.resolved':
			return m.agents_ev_alert_resolved();
		case WEBHOOK_EVENT:
			return m.agents_ev_webhook_received();
		case 'workload_unhealthy':
			return m.agents_ev_workload_unhealthy();
		case 'node_unhealthy':
			return m.agents_ev_node_unhealthy();
		case 'warning_events':
			return m.agents_ev_warning_events();
		case 'custom_condition':
			return m.agents_ev_custom_condition();
	}
	const [, condition = ''] = name.split('/');
	return conditionSentence(condition) || title || spelledOut(name);
}

/** A hint under an event, where the sentence needs one. */
export function eventHint(name: string): string {
	return name === 'asset.schema_changed' ? m.agents_ev_asset_schema_changed_hint() : '';
}

/** One event the picker offers. */
export interface EventChoice {
	/** What the trigger lists. */
	name: string;
	sentence: string;
	hint: string;
	/** The identifier, in small monospace beside the sentence. */
	raw: string;
	allowed: boolean;
	/** Switched off for its pipeline, so an agent that names it waits. */
	off: boolean;
}

/** The events a source offers, as the picker lists them: Kubernetes' workload conditions each on their own, every other trigger whole. */
export function eventChoices(source: EventSource | undefined): EventChoice[] {
	if (!source) return [];
	const out: EventChoice[] = [];
	const specs = [...source.events].sort(
		(a, b) => rank(PLUGIN_ORDER, a.name) - rank(PLUGIN_ORDER, b.name)
	);
	for (const spec of specs) {
		const known = new Map(WORKLOAD_CONDITIONS);
		const split =
			source.kind === 'plugin' &&
			!!spec.conditions?.length &&
			spec.conditions.every((c) => known.has(c.name));
		if (!split) {
			out.push({
				name: spec.name,
				sentence: eventSentence(spec.name, spec.title),
				hint: eventHint(spec.name),
				raw: spec.name,
				allowed: spec.allowed || spec.switched_on === false,
				off: spec.switched_on === false
			});
			continue;
		}
		const conditions = [...(spec.conditions ?? [])].sort(
			(a, b) =>
				rank(
					WORKLOAD_CONDITIONS.map(([c]) => c),
					a.name
				) -
				rank(
					WORKLOAD_CONDITIONS.map(([c]) => c),
					b.name
				)
		);
		for (const condition of conditions) {
			out.push({
				name: `${spec.name}/${condition.name}`,
				sentence: conditionSentence(condition.name),
				hint: '',
				raw: `${condition.name} / ${known.get(condition.name)}`,
				allowed: (spec.allowed && condition.allowed) || spec.switched_on === false,
				off: spec.switched_on === false
			});
		}
	}
	return out;
}

function rank(order: string[], name: string): number {
	const i = order.indexOf(name);
	return i < 0 ? order.length : i;
}

/** The kinds of object a plugin's chosen events can be about, for narrowing by kind. */
export function targetKinds(source: EventSource | undefined, events: string[]): string[] {
	const kinds = new Set<string>();
	for (const spec of source?.events ?? []) {
		if (events.length && !events.some((e) => e === spec.name || e.startsWith(`${spec.name}/`)))
			continue;
		for (const target of spec.targets ?? []) kinds.add(target.split('/').pop() ?? target);
	}
	return [...kinds].sort();
}

/** What makes two events the same problem, for the repeat question. */
export function sameProblemWords(kind: SourceKind | '', plugin: string): string {
	switch (kind) {
		case 'plugin':
			return plugin === 'kubernetes'
				? m.agents_same_problem_cluster()
				: m.agents_same_problem_plugin();
		case 'alert':
			return plugin === GENERIC_WEBHOOK
				? m.agents_same_problem_webhook()
				: m.agents_same_problem_alert();
		case 'catalogue':
			return m.agents_same_problem_catalogue();
		case 'pipelines':
			return m.agents_same_problem_pipelines();
		default:
			return '';
	}
}

/** Text as it goes on in a sentence: "a table appears". A first word with a capital further in, such as DAG or BigQuery, is a name and stays as it is. */
export function lowerFirst(text: string): string {
	return /^\S+\p{Lu}/u.test(text) ? text : text.charAt(0).toLocaleLowerCase() + text.slice(1);
}
