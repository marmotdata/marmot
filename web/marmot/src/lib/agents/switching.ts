import type { EventSource, SwitchOn } from './api.ts';
import type { AgentDraft } from './draft.ts';
import type { RunnerSource } from './served.ts';
import { lookupAction } from './tools.ts';

// What has to be switched on before an agent can run. Saving an agent never switches anything on, so every place that saves or shows one says what it waits for.

const keyOf = (s: SwitchOn) => `${s.pipeline}/${s.kind}/${s.name}`;

/** The tools and events a draft uses that are switched off: what the pipelines report now, and what the server said when it drafted the agent for a pipeline that reports nothing here. */
export function needsSwitchingOn(
	draft: AgentDraft,
	runners: RunnerSource[],
	sources: EventSource[] | null
): SwitchOn[] {
	const out = new Map<string, SwitchOn>();
	const add = (s: SwitchOn) => {
		if (!out.has(keyOf(s))) out.set(keyOf(s), s);
	};
	const on = draft.when === 'event' && draft.on.kind === 'plugin' ? draft.on : null;
	const triggers = new Set((on?.events ?? []).map((e) => e.split('/')[0]));

	const source = on && sources?.find((s) => s.kind === 'plugin' && s.plugin === on.plugin);
	const known = new Set((source?.instances ?? []).map((i) => i.name));

	for (const need of draft.needs) {
		if (need.kind === 'tool') {
			const used = draft.actions.some((b) => b.source === need.pipeline && b.action === need.name);
			const report = runners.find((r) => r.source === need.pipeline)?.report;
			const spec = lookupAction(report?.report, need.name).spec;
			if (used && spec?.switched_on !== true) add(need);
		} else if (triggers.has(need.name) && !known.has(need.pipeline)) add(need);
	}
	for (const b of draft.actions) {
		const report = runners.find((r) => r.source === b.source)?.report;
		const spec = lookupAction(report?.report, b.action).spec;
		if (spec?.switched_on === false)
			add({ pipeline: b.source, kind: 'tool', name: b.action, title: b.title || spec.title });
	}
	if (on) {
		for (const instance of source?.instances ?? []) {
			if (on.sources.length && !on.sources.includes(instance.name)) continue;
			for (const name of instance.off ?? [])
				if (triggers.has(name))
					add({
						pipeline: instance.name,
						kind: 'trigger',
						name,
						title: source?.events.find((e) => e.name === name)?.title
					});
		}
	}
	return [...out.values()];
}
