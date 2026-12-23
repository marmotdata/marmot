import { m } from '#lib/paraglide/messages.js';
import { valueText } from '#lib/changes/view.ts';
import { eventSentence } from './events.ts';
import { dayAt } from './times.ts';
import type { AgentRun, TriggerDetail, TriggerEvent } from './api.ts';

// What started a run, as the run's page lists it: alerts and requests other systems sent, and events of Marmot's own catalog.

export interface StartEvent {
	title: string;
	/** What it was about, by name: its target, labels and facts. */
	facts: [string, string][];
	detail: string;
	/** The body a webhook was sent, or empty. */
	payload: string;
	/** Only the start of the payload was kept. */
	cut: boolean;
	/** Another system sent it, so nobody has checked what it says. */
	outside: boolean;
}

function targetText(target: TriggerEvent['target']): string {
	return [target?.kind, target?.namespace, target?.name].filter(Boolean).join(' / ');
}

function oneEvent(event: TriggerEvent): StartEvent {
	const name = event.event || event.type || event.trigger;
	const facts: [string, string][] = [];
	const from = event.source || event.pipeline;
	if (from) facts.push([m.agents_sum_term_from(), from]);
	const about = targetText(event.target) || event.name || event.mrn;
	if (about) facts.push([m.agents_start_about(), about]);
	if (event.result) facts.push([m.agents_start_result(), event.result]);
	for (const part of [event.labels, event.facts])
		for (const [name, value] of Object.entries(part ?? {})) facts.push([name, valueText(value)]);
	return {
		title: name ? eventSentence(name) : '',
		facts,
		detail: event.detail ?? '',
		payload: event.payload ?? '',
		cut: !!event.payload_cut,
		// A Marmot event has a type, and what another system sent has an event
		outside: !event.type
	};
}

function allEvents(detail: TriggerDetail | undefined): TriggerEvent[] {
	return [
		...(detail?.alerts ?? []),
		...(detail?.alert && !detail.alerts?.length ? [detail.alert] : []),
		...(detail?.events ?? [])
	];
}

export function startEvents(detail: TriggerDetail | undefined): StartEvent[] {
	return allEvents(detail).map(oneEvent);
}

/** What a run someone started was given to work from, in a sentence, or empty when it was given nothing. */
export function runOnPast(run: Pick<AgentRun, 'trigger' | 'trigger_detail'>): string {
	const event = run.trigger === 'manual' ? allEvents(run.trigger_detail)[0] : undefined;
	const when = dayAt(event?.observed_at ?? event?.at);
	if (!event || !when) return '';
	if (event.event === 'webhook.received') return m.agents_run_on_request({ when });
	if (event.type === 'ingestion.finished') return m.agents_run_on_pipeline({ when });
	return m.agents_run_on_event({ when });
}
