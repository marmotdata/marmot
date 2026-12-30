import { getSourceActions } from './api.ts';
import type { EventSource, SourceActions } from './api.ts';

// What each source's runner reports, read once per form: the trigger picker and the actions picker both need it, and a runner's report only changes when it enrols again.

const reports = new Map<string, Promise<SourceActions | null>>();

/** The runner's report for a source, null when no runner has reported for it. A failed read is forgotten so it can be tried again. */
export function sourceReport(source: string): Promise<SourceActions | null> {
	const key = source.trim();
	let pending = reports.get(key);
	if (!pending) {
		pending = getSourceActions(key);
		reports.set(key, pending);
		pending.catch(() => reports.delete(key));
	}
	return pending;
}

/** Forgets every report, so a form opened again reads them afresh. */
export function forgetReports() {
	reports.clear();
}

/** A served source with what its runner reported. */
export interface RunnerSource {
	source: string;
	report: SourceActions;
}

/** The served sources whose runner reported anything, read together. A source that cannot be read is left out rather than failing the rest. */
export async function runnerSources(names: string[]): Promise<RunnerSource[]> {
	const found = await Promise.all(
		names.map((name) =>
			sourceReport(name)
				.then((report) => (report ? { source: name, report } : null))
				.catch(() => null)
		)
	);
	return found.filter((s): s is RunnerSource => s !== null);
}

/** The served sources to read reports for: the names the caller may list, with every runner source the event sources name. */
export function servedNames(listed: string[] | null, sources: EventSource[]): string[] {
	const fromEvents = sources
		.filter((s) => s.kind === 'plugin')
		.flatMap((s) => s.instances.map((i) => i.name));
	return [...new Set([...(listed ?? []), ...fromEvents])];
}
