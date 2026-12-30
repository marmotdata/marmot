import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { eventSentence, sourceName } from './events.ts';
import { unescapeBreaks } from './template.ts';
import { describeCron as describeScheduleEn } from '@marmotdata/elements/classes/cron-field.js';
import { describeCron, formatRunDuration } from '#components/runs/pipeline.ts';
import { regularCron } from '#lib/utils/cron.ts';
import { dateLocale } from '#lib/utils/dateLocale.ts';
import { formatNext } from './times.ts';
import { zoneWords } from './zones.ts';
import { channelLabel } from '#lib/chat/platforms.ts';
import type { LimitKey, ReportsTo, RunAs, RunStatus, AgentRun, AgentTrigger } from './api.ts';

// Words for the values the Agents API returns. Anything the server adds later that this file does not know is shown as the server sent it.

/**
 * A cron schedule in words, with whose clock it is on. The design system's describer says it the way
 * the schedule editor does ("Every Monday at 09:00 UTC") but only in English and only in UTC; other
 * locales get the translated describer with the clock added.
 */
export function scheduleInWords(cron: string, zone = ''): string {
	if (getLocale() === 'en') {
		const words = describeScheduleEn(regularCron(cron));
		if (words)
			return words
				.replace(/^(Every (?:hour|\d+ hours)) at minute 0\b/, '$1')
				.replace(/^At minute (\d+) past hours (\d+) to (\d+) /, (_, minute, from, to) => {
					const at = (hour: string) => `${hour.padStart(2, '0')}:${minute.padStart(2, '0')}`;
					return `Every hour from ${at(from)} to ${at(to)} `;
				})
				.replace(/ UTC\b/, ` ${zoneWords(zone)}`);
	}
	return m.agents_trigger_schedule_zone({ schedule: describeCron(cron), zone: zoneWords(zone) });
}

/** One line saying when an agent runs: once, a schedule in words, or the events it waits for. */
export function triggerSummary(trigger: AgentTrigger | undefined): string {
	switch (trigger?.type) {
		case 'once':
			return trigger.run_at
				? m.agents_trigger_once_at({ date: formatOn(trigger.run_at, trigger.time_zone) })
				: m.agents_trigger_once();
		case 'schedule':
			return trigger.cron
				? scheduleInWords(trigger.cron, trigger.time_zone)
				: m.agents_trigger_type_schedule();
		case 'manual':
			return m.agents_trigger_manual();
		case 'event': {
			const on = trigger.on;
			if (!on?.events?.length) return m.agents_when_event();
			const events = on.events.map((e) => eventSentence(e, '', on.filter?.result));
			let what = events.join(', ');
			try {
				what = new Intl.ListFormat(getLocale(), { style: 'long', type: 'disjunction' }).format(
					events
				);
			} catch {
				// The comma-separated list stands
			}
			return m.agents_sum_event({ what, from: sourceName(on.source_kind, on.plugin) });
		}
		default:
			return '';
	}
}

/** What started a run. */
export function runTriggerLabel(trigger: string | undefined): string {
	switch (trigger) {
		case 'once':
			return m.agents_run_trigger_once();
		case 'schedule':
			return m.agents_run_trigger_schedule();
		case 'event':
			return m.agents_run_trigger_event();
		case 'manual':
			return m.agents_run_trigger_manual();
		case 'alert':
			return m.agents_run_trigger_event();
		default:
			return trigger ?? '';
	}
}

/** True while a run can still change: the page keeps polling and Cancel is offered. */
export function isActive(status: RunStatus | string | undefined): boolean {
	return status === 'pending' || status === 'running';
}

/** How long a run took, or has been going. Empty until it starts. */
export function runDuration(run: Pick<AgentRun, 'started_at' | 'finished_at'>): string {
	if (!run.started_at) return '';
	const end = run.finished_at ? new Date(run.finished_at).getTime() : Date.now();
	return formatRunDuration(Math.max(0, end - new Date(run.started_at).getTime()));
}

/** Why a run failed, in words. The server's own message is shown next to it. */
export function errorCodeLabel(code: string | undefined): string {
	switch (code) {
		case 'step_limit':
			return m.agents_error_step_limit();
		case 'query_limit':
			return m.agents_error_query_limit();
		case 'token_limit':
			return m.agents_error_token_limit();
		case 'timeout':
			return m.agents_error_timeout();
		case 'sensitive_data':
			return m.agents_error_sensitive_data();
		case 'no_price':
			return m.agents_error_no_price();
		case 'budget_reached':
			return m.agents_error_budget_reached();
		case 'untraceable_result':
			return m.agents_error_untraceable_result();
		case 'no_result':
			return m.agents_error_no_result();
		case 'model_refused':
			return m.agents_error_model_refused();
		case 'model_busy':
			return m.agents_error_model_busy();
		case 'model_unavailable':
			return m.agents_error_model_unavailable();
		case 'tools_unavailable':
			return m.agents_error_tools_unavailable();
		case 'no_model':
		case 'no_default':
			return m.agents_error_no_model();
		case 'event_undecided':
			return m.agents_error_event_undecided();
		case 'context_too_small':
			return m.agents_error_context_too_small();
		case 'model_error':
			return m.agents_error_model_error();
		case 'run_as_unavailable':
			return m.agents_error_run_as_unavailable();
		case 'interrupted':
			return m.agents_error_interrupted();
		case 'limit_exceeded':
			return m.agents_error_limit_exceeded();
		case 'internal':
			return m.agents_error_internal();
		case 'cancelled':
			return m.agents_error_cancelled();
		case 'not_completed':
			return m.agents_outcome_not_completed();
		case 'declined':
			return m.agents_outcome_declined();
		default:
			return code ?? '';
	}
}

/** Who an agent reports to, by name, with a channel's as its platform writes it. */
export function reportsToName(to: ReportsTo): string {
	return to.name && to.provider ? channelLabel(to.provider, to.name) : to.name || to.id;
}

export type OutcomeState =
	'succeeded' | 'partial' | 'waiting' | 'failed' | 'running' | 'queued' | 'cancelled' | 'skipped';

export interface OutcomeBadge {
	/** The status pill state, which picks its tone and glyph. */
	state: OutcomeState;
	label: string;
	/** For a run that failed without handing anything in: why, in words. */
	detail: string;
}

/**
 * What a run came to, as one badge. The agent's own outcome wins over the run status, so a run the
 * agent declined or could not finish never reads as a success. Runs from before outcomes existed
 * fall back to their status.
 */
export function outcomeBadge(
	run: Pick<AgentRun, 'status' | 'outcome' | 'error_code' | 'waits_for_approval'> | undefined
): OutcomeBadge {
	const none = { detail: '' };
	switch (run?.status) {
		case 'pending':
			return { ...none, state: 'queued', label: m.agents_outcome_queued() };
		case 'running':
			return { ...none, state: 'running', label: m.agents_outcome_running() };
		case 'cancelled':
			return { ...none, state: 'cancelled', label: m.agents_outcome_cancelled() };
	}
	// How it went is not settled while people decide on what it asked for
	if (run?.waits_for_approval && run.status === 'succeeded')
		return { ...none, state: 'waiting', label: m.agents_outcome_waiting() };
	switch (run?.outcome) {
		case 'completed':
			return { ...none, state: 'succeeded', label: m.agents_outcome_completed() };
		case 'partial':
			return { ...none, state: 'partial', label: m.agents_outcome_partial() };
		case 'not_completed':
			return { ...none, state: 'failed', label: m.agents_outcome_not_completed() };
		case 'declined':
			return { ...none, state: 'failed', label: m.agents_outcome_declined() };
		case 'nothing_found':
			return { ...none, state: 'skipped', label: m.agents_outcome_nothing_found() };
	}
	if (run?.status === 'succeeded') {
		return { ...none, state: 'succeeded', label: m.agents_outcome_completed() };
	}
	// A limit stopped it, its own or one on every agent, so the agent itself did not fail
	if (run?.error_code === 'limit_exceeded' || run?.error_code === 'budget_reached') {
		return {
			state: 'cancelled',
			label: m.agents_outcome_limit(),
			detail: errorCodeLabel(run.error_code)
		};
	}
	return {
		state: 'failed',
		label: m.agents_outcome_failed(),
		detail: errorCodeLabel(run?.error_code)
	};
}

/** An excerpt as one line of plain text: markdown markers the model wrote are dropped, never interpreted. */
export function excerptLine(text: string | undefined): string {
	return unescapeBreaks(text ?? '')
		.replace(/\*\*|__|`/g, '')
		.replace(/\s+/g, ' ')
		.trim();
}

/** A time to come with its weekday and the reader's time zone, for the next run of a schedule that is set in UTC. */
export function formatNextDay(iso: string | undefined): string {
	if (!iso) return '';
	const date = new Date(iso);
	if (Number.isNaN(date.getTime())) return iso;
	return date.toLocaleString(dateLocale(), {
		weekday: 'long',
		month: 'short',
		day: 'numeric',
		hour: '2-digit',
		minute: '2-digit',
		hourCycle: 'h23',
		timeZoneName: 'short'
	});
}

export function limitLabel(key: LimitKey): string {
	switch (key) {
		case 'max_steps':
			return m.agents_limit_max_steps();
		case 'max_queries':
			return m.agents_limit_max_queries();
		case 'max_rows':
			return m.agents_limit_max_rows();
		case 'max_tokens':
			return m.agents_limit_max_tokens();
		case 'timeout_seconds':
			return m.agents_limit_timeout_seconds();
	}
}

/** The name an agent or run works as, with the id as a last resort. */
export function runAsName(runAs: RunAs | undefined): string {
	return runAs?.name || runAs?.id || '';
}

/** A time as UTC, the zone schedules are set in, for the words that describe one. */
export function formatOn(iso: string | undefined, zone = ''): string {
	if (!iso) return '';
	const date = new Date(iso);
	if (Number.isNaN(date.getTime())) return iso;
	const time = date.toLocaleString(dateLocale(), {
		year: 'numeric',
		month: 'short',
		day: 'numeric',
		hour: '2-digit',
		minute: '2-digit',
		hourCycle: 'h23',
		timeZone: zone || 'UTC'
	});
	return m.agents_time_on({ time, zone: zoneWords(zone) });
}

/** A time still to come, relative while it is within a week ("in 3 hours"), as a date after that. */
export function formatAhead(iso: string | undefined): string {
	if (!iso) return '';
	const date = new Date(iso);
	if (Number.isNaN(date.getTime())) return iso;
	const mins = Math.max(0, Math.round((date.getTime() - Date.now()) / 60000));
	const rtf = new Intl.RelativeTimeFormat(getLocale(), { numeric: 'auto' });
	if (mins < 60) return rtf.format(Math.max(1, mins), 'minute');
	if (mins < 60 * 24) return rtf.format(Math.round(mins / 60), 'hour');
	if (mins < 60 * 24 * 7) return rtf.format(Math.round(mins / (60 * 24)), 'day');
	return formatNext(iso);
}
