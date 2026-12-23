import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { DEFAULT_COOLDOWN, inputFromDraft, type DraftBinding, type AgentDraft } from './draft.ts';
import { bySource } from './review.ts';
import { anyInstanceLabel, isGenericWebhook, sourceName } from './events.ts';
import { durationWords, eventsWords, fromWords, onlyWords, whenPhrase } from './summary.ts';

// An agent said back in the order it happens: what starts it, what it looks at and what it may change. Everything here is built from the draft's own parts, never by a model.

/** The one place a delivery names where it goes, as the backend reads it. */
const DELIVERY_PARAM = 'channel';

/** The steps an agent's review shows, in the order they happen. */
export type StepPart = 'when' | 'reads' | 'changes';

const STEP_PARTS: StepPart[] = ['when', 'reads', 'changes'];

/** "a, b and c" without the serial comma, as British English writes it. */
export function andList(items: string[]): string {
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

/** Whether an alert or a plugin's event starts the agent, which then may change only what that is about. */
export const alertStarted = (draft: Pick<AgentDraft, 'when' | 'on'>): boolean =>
	draft.when === 'event' &&
	(draft.on.kind === 'plugin' || draft.on.kind === 'alert') &&
	!isGenericWebhook(draft.on);

/** The limits a change is held to, in a line: "Only what the event is about · Limited to payments". */
export function scopeWords(binding: DraftBinding, alertStarted: boolean): string {
	const parts: string[] = [];
	if (alertStarted && !binding.anyTarget && !isDelivery(binding))
		parts.push(m.agents_steps_alert_only());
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
			return whenPhrase(draft);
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

/** The trigger's details under its lead: where events come from, and how it runs again or takes several at once where someone chose that. */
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
	// What a new agent would do anyway is left to the step's editor
	if (draft.repeat === 'after_cooldown' && draft.cooldown !== DEFAULT_COOLDOWN)
		rows.push({
			term: m.agents_steps_term_again(),
			value: m.agents_steps_again_after({ duration: durationWords(Number(draft.cooldown) || 0) })
		});
	if (draft.concurrency !== 'coalesce')
		rows.push({
			term: m.agents_steps_term_several(),
			value:
				draft.concurrency === 'queue'
					? m.agents_steps_several_queue()
					: m.agents_steps_several_ignore()
		});
	return rows;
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
		changes: pick((b) => b.risk > 0)
	};
}

/** The steps whose content differs between two versions of an agent. */
export function changedSteps(before: AgentDraft, after: AgentDraft): StepPart[] {
	const was = stepKeys(before);
	const now = stepKeys(after);
	return STEP_PARTS.filter((part) => was[part] !== now[part]);
}

/** What saving would change about an agent besides its instructions, a line each, and nothing about what stays. */
export function differences(before: AgentDraft, after: AgentDraft): string[] {
	const parts = changedSteps(before, after);
	const lines: string[] = [];
	if (parts.includes('when')) {
		const was = startsLead(before);
		const now = startsLead(after);
		lines.push(was === now ? m.agents_differs_when_details() : m.agents_differs_when({ was, now }));
	}
	if (!parts.includes('reads') && !parts.includes('changes')) return lines;
	const tool = (b: DraftBinding) =>
		m.assistant_draft_tool_on({ tool: b.title || b.action, source: b.source });
	const same = (a: DraftBinding) => (b: DraftBinding) =>
		a.source === b.source && a.action === b.action;
	const input = (draft: AgentDraft, b: DraftBinding) =>
		JSON.stringify(inputFromDraft({ ...draft, actions: [b] }).actions);
	for (const b of after.actions) {
		const old = before.actions.find(same(b));
		if (!old) lines.push(m.agents_differs_added({ tool: tool(b) }));
		else if (input(before, old) !== input(after, b))
			lines.push(m.agents_differs_limits({ tool: tool(b) }));
	}
	for (const b of before.actions)
		if (!after.actions.some(same(b))) lines.push(m.agents_differs_removed({ tool: tool(b) }));
	return lines;
}

/** The most changes the short form names before it says how many more there are. */
const SHORT_CHANGES = 3;

/** An agent's tools in a few words each, for its card in chat. */
export interface ShortTools {
	/** "prod · 1 tool" for each pipeline it may only look at. */
	uses: string;
	/** What it may change, with those that run without asking first. */
	changes: { key: string; title: string; asks: boolean }[];
	/** How many changes are not among them. Never one that runs without asking. */
	more: number;
}

/** Says which pipeline a change is on only where the line above does not already. */
export function shortTools(bindings: DraftBinding[]): ShortTools {
	const reads = bySource(bindings.filter((b) => b.risk === 0));
	const writes = bindings.filter((b) => b.risk > 0);
	const onlyOne = reads.length === 1 && writes.every((b) => b.source === reads[0].source);
	const free = writes.filter((b) => b.approvals === 0);
	const ordered = [...free, ...writes.filter((b) => b.approvals > 0)];
	const shown = ordered.slice(0, Math.max(SHORT_CHANGES, free.length));
	return {
		uses: reads
			.map((g) => m.assistant_draft_uses({ source: g.source, count: g.items.length }))
			.join(', '),
		changes: shown.map((b) => {
			const tool = b.title || b.action;
			return {
				key: `${b.source}/${b.action}`,
				title: onlyOne ? tool : m.assistant_draft_tool_on({ tool, source: b.source }),
				asks: b.approvals > 0
			};
		}),
		more: ordered.length - shown.length
	};
}
