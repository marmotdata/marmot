import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { inputFromDraft, type DraftBinding, type AgentDraft } from './draft';
import {
	anyInstanceLabel,
	eventSentence,
	isGenericWebhook,
	pluginName,
	sourceName
} from './events';
import { durationWords, eventsWords, fromWords, onlyWords, whenPhrase } from './summary';

// An agent said back in the order it happens: what starts it, what it looks at, what it may change and how it tells people. Everything here is built from the draft's own parts, never by a model.

/** The one place a delivery names where it goes, as the backend reads it. */
const DELIVERY_PARAM = 'channel';

/** A run of the summary sentence: plain text, or a key noun set in bold. */
export interface StoryPart {
	text: string;
	strong?: boolean;
}

/** The steps an agent's review shows, in the order they happen. */
export type StepPart = 'when' | 'reads' | 'changes' | 'results' | 'model';

const STEP_PARTS: StepPart[] = ['when', 'reads', 'changes', 'results', 'model'];

/** "a, b and c" without the serial comma, as British English writes it. */
function andList(items: string[]): string {
	const locale = getLocale() === 'en' ? 'en-GB' : getLocale();
	try {
		return new Intl.ListFormat(locale, { style: 'long', type: 'conjunction' }).format(items);
	} catch {
		return items.join(', ');
	}
}

function orList(items: string[]): string {
	const locale = getLocale() === 'en' ? 'en-GB' : getLocale();
	try {
		return new Intl.ListFormat(locale, { style: 'long', type: 'disjunction' }).format(items);
	} catch {
		return items.join(', ');
	}
}

function lowerFirst(text: string): string {
	return text.charAt(0).toLocaleLowerCase() + text.slice(1);
}

/** The channel a binding pins a post to, written with its #, or empty when the model may choose. */
export function deliveryChannel(binding: DraftBinding): string {
	const values = binding.params[DELIVERY_PARAM]?.values ?? [];
	if (values.length !== 1) return '';
	return values[0].startsWith('#') ? values[0] : `#${values[0]}`;
}

/** A write that only posts the result to a channel its binding fixes: bounded, undoable and aimed at one channel. The backend lets it run without approval by the same test. */
export function isDelivery(binding: DraftBinding): boolean {
	return binding.risk === 1 && binding.reversibility === 'reversible' && !!deliveryChannel(binding);
}

function namesOf(binding: DraftBinding): string[] {
	return (binding.approvers ?? []).map((a) => a.name || a.username || a.id);
}

/** Who the writes wait on, across all of them, as one name or a choice ("Admin User", "DevEx or Sam"), or empty when none needs approval. */
export function asksFirst(bindings: DraftBinding[]): string {
	return orList([...new Set(bindings.filter((b) => b.approvals > 0).flatMap(namesOf))]);
}

export function needsApproval(bindings: DraftBinding[]): boolean {
	return bindings.some((b) => b.approvals > 0);
}

/** The pill a step's writes end with: who they wait on, or that they go ahead without asking. */
export function asksWords(bindings: DraftBinding[]): string {
	const who = asksFirst(bindings);
	if (who) return m.agents_steps_asks({ who });
	return needsApproval(bindings) ? m.agents_steps_asks_anyone() : '';
}

/** The source's plugin, for its logo and its name. */
export function pluginOf(binding: DraftBinding, plugins: Record<string, string>): string {
	return binding.plugin || plugins[binding.source] || '';
}

/** "#ops on Discord". */
export function deliveryWords(binding: DraftBinding, plugins: Record<string, string>): string {
	const plugin = pluginOf(binding, plugins);
	const channel = deliveryChannel(binding);
	return plugin ? m.agents_steps_post_where({ channel, provider: pluginName(plugin) }) : channel;
}

/** The limits a change is held to, in a line: "Only what the alert is about · Limited to payments". */
export function scopeWords(binding: DraftBinding, alertStarted: boolean): string {
	const parts: string[] = [];
	if (alertStarted && !binding.anyTarget) parts.push(m.agents_steps_alert_only());
	const values = Object.values(binding.params).flatMap((n) => n.values);
	if (values.length) parts.push(m.agents_steps_limited({ values: andList(values) }));
	return parts.join(' · ');
}

/** What starts the agent, as the lead sentence of its first step. */
export function startsLead(draft: AgentDraft): string {
	switch (draft.when) {
		case 'manual':
			return m.agents_when_manual();
		case 'schedule':
			return draft.whenWords || whenPhrase(draft);
		default: {
			const on = draft.on;
			if (!on.kind || !on.events.length) return m.agents_when_event();
			if (on.kind === 'alert' && on.events.length === 1) {
				const source = sourceName(on.kind, on.plugin);
				if (on.events[0] === 'alert.firing') return m.agents_steps_alert_firing({ source });
				if (on.events[0] === 'alert.resolved') return m.agents_steps_alert_resolved({ source });
			}
			return m.agents_steps_when_event({ what: lowerFirst(eventsWords(on)) });
		}
	}
}

/** Who is told about each run: a team or person the agent names, or whoever saves it. */
export function reportsLead(draft: AgentDraft): string {
	const to = draft.reportsTo;
	return to ? m.agents_steps_tells_name({ name: to.name || to.id }) : m.agents_steps_tells_you();
}

/** The trigger's details under its lead: where events come from, how soon it runs again and what happens when several arrive. */
export function startsDetails(draft: AgentDraft): { term: string; value: string }[] {
	if (draft.when !== 'event' || !draft.on.kind) return [];
	const on = draft.on;
	const rows: { term: string; value: string }[] = [];
	if (on.kind === 'alert')
		rows.push({
			term: isGenericWebhook(on) ? m.agents_sum_term_from() : m.agents_steps_term_alerts(),
			value: on.sources.length ? andList(on.sources) : anyInstanceLabel(on.kind, on.plugin)
		});
	else rows.push({ term: m.agents_sum_term_from(), value: fromWords(on) });
	const only = onlyWords(on);
	if (only) rows.push({ term: m.agents_sum_term_only(), value: only });
	rows.push({
		term: m.agents_steps_term_again(),
		value:
			draft.repeat === 'after_cooldown'
				? m.agents_steps_again_after({
						duration: durationWords(Number(draft.cooldown) || 0)
					})
				: m.agents_steps_again_every()
	});
	rows.push({
		term: m.agents_steps_term_several(),
		value:
			draft.concurrency === 'queue'
				? m.agents_steps_several_queue()
				: draft.concurrency === 'ignore'
					? m.agents_steps_several_ignore()
					: m.agents_steps_several_coalesce()
	});
	return rows;
}

// Message values go in as markers, so the bold nouns can be found again in whatever order a sentence puts them
const OPEN = '\u0001';
const CLOSE = '\u0002';

function marked(values: string[]): string[] {
	return values.map((_, i) => `${OPEN}${i}${CLOSE}`);
}

function unmark(text: string, values: string[]): StoryPart[] {
	const out: StoryPart[] = [];
	const pattern = new RegExp(`${OPEN}(\\d+)${CLOSE}`, 'g');
	let last = 0;
	for (const match of text.matchAll(pattern)) {
		if (match.index > last) out.push({ text: text.slice(last, match.index) });
		out.push({ text: values[Number(match[1])], strong: true });
		last = match.index + match[0].length;
	}
	if (last < text.length) out.push({ text: text.slice(last) });
	return out;
}

/** The whole agent in one sentence, with its key nouns bold: "When a Grafana alert fires, it looks at Grafana and Kubernetes, may roll back a deployment once Admin User approves and posts the result to #ops." */
export function storyOf(draft: AgentDraft, plugins: Record<string, string>): StoryPart[] {
	const values: string[] = [];
	const bold = (value: string) => {
		values.push(value);
		return marked(values)[values.length - 1];
	};

	let start: string;
	if (draft.when === 'manual') start = m.agents_story_start_manual();
	else if (draft.when === 'schedule') start = bold(draft.whenWords || whenPhrase(draft));
	else if (draft.on.kind === 'alert' && !isGenericWebhook(draft.on))
		start = m.agents_story_start_alert({
			alert: bold(m.agents_story_alert({ source: sourceName('alert', draft.on.plugin) }))
		});
	else if (draft.on.kind && draft.on.events.length)
		start = m.agents_story_start_event({
			what: bold(lowerFirst(orList(draft.on.events.map((e) => eventSentence(e)))))
		});
	else start = m.agents_story_start_manual();

	const reads = draft.actions.filter((b) => b.risk === 0);
	const looked = [
		...new Set(
			reads.map((b) => pluginOf(b, plugins)).map((p, i) => (p ? pluginName(p) : reads[i].source))
		)
	];
	const clauses = [
		m.agents_story_looks({
			what: bold(looked.length ? andList(looked) : m.agents_story_catalogue())
		})
	];

	const writes = draft.actions.filter((b) => b.risk > 0);
	const changes = writes.filter((b) => !isDelivery(b));
	const deliveries = writes.filter(isDelivery);
	if (changes.length) {
		const change = bold(andList(changes.map((b) => lowerFirst(b.title || b.action))));
		const who = asksFirst(changes);
		clauses.push(
			who
				? m.agents_story_may_asks({ change, who })
				: needsApproval(changes)
					? m.agents_story_may_approved({ change })
					: m.agents_story_may({ change })
		);
	}
	if (deliveries.length) {
		const where = bold(andList([...new Set(deliveries.map(deliveryChannel))]));
		const who = asksFirst(deliveries);
		clauses.push(
			who
				? m.agents_story_posts_asks({ where, who })
				: needsApproval(deliveries)
					? m.agents_story_posts_approved({ where })
					: m.agents_story_posts({ where })
		);
	} else clauses.push(m.agents_story_keeps());

	return unmark(m.agents_story({ start, rest: andList(clauses) }), values);
}

/** What each step holds, as text that changes only when what the step says could. */
function stepKeys(draft: AgentDraft): Record<StepPart, string> {
	const input = inputFromDraft(draft);
	const pick = (test: (b: DraftBinding) => boolean) =>
		input.actions
			.filter((_, i) => test(draft.actions[i]))
			.map((b) => JSON.stringify(b))
			.sort()
			.join('\n');
	return {
		when: JSON.stringify(input.trigger),
		reads: pick((b) => b.risk === 0),
		changes: pick((b) => b.risk > 0 && !isDelivery(b)),
		results: JSON.stringify(input.reports_to ?? null) + pick(isDelivery),
		model: input.model_connection_id ?? ''
	};
}

/** The steps whose content differs between two versions of an agent. */
export function changedSteps(before: AgentDraft, after: AgentDraft): StepPart[] {
	const was = stepKeys(before);
	const now = stepKeys(after);
	return STEP_PARTS.filter((part) => was[part] !== now[part]);
}
