import type { EventSource, SwitchOn } from './api';
import type { AgentDraft } from './draft';
import type { RunnerSource } from './served';
import { lookupAction } from './tools';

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

	for (const need of draft.needs) {
		if (need.kind === 'tool') {
			const used = draft.actions.some((b) => b.source === need.pipeline && b.action === need.name);
			const report = runners.find((r) => r.source === need.pipeline)?.report;
			const spec = lookupAction(report?.report, need.name).spec;
			if (used && spec?.switched_on !== true) add(need);
		} else if (triggers.has(need.name)) add(need);
	}
	for (const b of draft.actions) {
		const report = runners.find((r) => r.source === b.source)?.report;
		const spec = lookupAction(report?.report, b.action).spec;
		if (spec?.switched_on === false)
			add({ pipeline: b.source, kind: 'tool', name: b.action, title: b.title || spec.title });
	}
	if (on) {
		const source = sources?.find((s) => s.kind === 'plugin' && s.plugin === on.plugin);
		const pipelines = on.sources.length ? on.sources : (source?.instances ?? []).map((i) => i.name);
		for (const spec of source?.events ?? [])
			if (triggers.has(spec.name) && spec.switched_on === false)
				for (const pipeline of pipelines)
					add({ pipeline, kind: 'trigger', name: spec.name, title: spec.title });
	}
	return [...out.values()];
}
