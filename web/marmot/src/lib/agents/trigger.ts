import { m } from '#lib/paraglide/messages.js';
import { valueText } from '#lib/changes/view.ts';
import { eventSentence } from './events.ts';
import type { TriggerDetail, TriggerEvent } from './api.ts';

// What started a run, as the run's page lists it. Every word of it came from another system.

export interface StartEvent {
	title: string;
	/** What it was about, by name: its target, labels and facts. */
	facts: [string, string][];
	detail: string;
	/** The body a webhook was sent, or empty. */
	payload: string;
	/** Only the start of the payload was kept. */
	cut: boolean;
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
		cut: !!event.payload_cut
	};
}

export function startEvents(detail: TriggerDetail | undefined): StartEvent[] {
	const all = [
		...(detail?.alerts ?? []),
		...(detail?.alert && !detail.alerts?.length ? [detail.alert] : []),
		...(detail?.events ?? [])
	];
	return all.map(oneEvent);
}
