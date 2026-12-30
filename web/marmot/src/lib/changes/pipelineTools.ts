import type {
	PipelineTool,
	PipelineTools,
	PipelineTrigger,
	ToolParam,
	TriggerSettings
} from './api.ts';

// What is on for a pipeline is set as a whole, so a switch sends everything else back as it was

export interface Selection {
	tools: string[];
	triggers: Record<string, TriggerSettings>;
}

/** What is on now, with each event's own settings, as the API takes it. */
export function selectionOf(p: Pick<PipelineTools, 'tools' | 'triggers'>): Selection {
	return {
		tools: p.tools.filter((t) => t.on).map((t) => t.name),
		triggers: Object.fromEntries(
			p.triggers.filter((t) => t.on).map((t) => [t.name, t.settings ?? {}])
		)
	};
}

/** The tool that has to be switched on as well before a change by this one can be undone, or nothing when it is on already. */
export function undoNeeds(t: PipelineTool, tools: PipelineTool[]): PipelineTool | undefined {
	return t.on && t.inverse ? tools.find((o) => o.name === t.inverse && !o.on) : undefined;
}

export function withTool(s: Selection, name: string, on: boolean): Selection {
	const rest = s.tools.filter((t) => t !== name);
	return { ...s, tools: on ? [...rest, name] : rest };
}

/** Every tool that only reads, on or off. Changes and events stay as they are. */
export function withReads(
	s: Selection,
	tools: Pick<PipelineTool, 'name' | 'read_only'>[],
	on: boolean
): Selection {
	return tools.filter((t) => t.read_only).reduce((next, t) => withTool(next, t.name, on), s);
}

export function withTrigger(
	s: Selection,
	name: string,
	settings: TriggerSettings | null
): Selection {
	const { [name]: _, ...rest } = s.triggers;
	return { ...s, triggers: settings ? { ...rest, [name]: settings } : rest };
}

/** Whether an event has to be told something before it can be switched on. */
export function needsSettings(t: Pick<PipelineTrigger, 'params'>): boolean {
	return t.params.some((p) => p.required);
}

export type Draft = Record<string, string | boolean>;

/** An event's settings as a form holds them: a list is a line for each value. */
export function draftOf(params: ToolParam[], values: Record<string, unknown> = {}): Draft {
	return Object.fromEntries(
		params.map((p) => {
			const v = values[p.name];
			if (p.type === 'bool') return [p.name, v === true];
			if (Array.isArray(v)) return [p.name, v.join('\n')];
			return [p.name, v === undefined || v === null ? '' : String(v)];
		})
	);
}

/** The form's values as the API takes them, without the ones left empty. */
export function paramsOf(params: ToolParam[], draft: Draft): Record<string, unknown> {
	const out: Record<string, unknown> = {};
	for (const p of params) {
		const v = draft[p.name];
		if (typeof v === 'boolean') {
			if (v || p.required) out[p.name] = v;
			continue;
		}
		const text = (v ?? '').trim();
		if (!text) continue;
		if (p.type === 'int') out[p.name] = Number(text);
		else if (p.type === 'enum_list' || p.type === 'string_list')
			out[p.name] = [
				...new Set(
					text
						.split('\n')
						.map((l) => l.trim())
						.filter(Boolean)
				)
			];
		else out[p.name] = text;
	}
	return out;
}

/** The first parameter that is needed and still empty, or a number that is none. */
export function missing(params: ToolParam[], draft: Draft): ToolParam | undefined {
	const values = paramsOf(params, draft);
	return params.find((p) => {
		const v = values[p.name];
		return (p.required && v === undefined) || (typeof v === 'number' && !Number.isInteger(v));
	});
}

/** A cooldown such as 1h30m0s in minutes, or null when it is not one. */
export function cooldownMinutes(text: string | undefined): number | null {
	const parts = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(text ?? '');
	if (!text || !parts) return null;
	return (
		Number(parts[1] ?? 0) * 60 + Number(parts[2] ?? 0) + Math.round(Number(parts[3] ?? 0) / 60)
	);
}
