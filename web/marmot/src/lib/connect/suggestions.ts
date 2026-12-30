import { fetchApi } from '#lib/api.ts';

/** A source Marmot has seen that no pipeline reads. `config` holds the plugin's settings for its address, and the user name an official image makes by default. */
export interface SourceSuggestion {
	id: string;
	plugin_id: string;
	name: string;
	icon?: string;
	address: string;
	config: Record<string, string | number>;
	/** A container on its host, or a file of a repository, which `others` more repositories name as well. `image` is set when it is not one the makers of the source publish. */
	seen: {
		kind: 'container' | 'file';
		name: string;
		host: string;
		others?: number;
		image?: string;
	};
}

/** What a suggestion is called: a container by its own name, and what only a file names by its kind of source. */
export function nameOf(s: SourceSuggestion): string {
	return s.seen.kind === 'file' ? s.name : s.seen.name;
}

export async function listSuggestions(
	limit = 100
): Promise<{ suggestions: SourceSuggestion[]; total: number }> {
	const res = await fetchApi(`/ingestion/suggestions?limit=${limit}`);
	if (!res.ok) throw new Error(res.statusText);
	const data = await res.json();
	return { suggestions: data.suggestions ?? [], total: data.total ?? 0 };
}

/** The plugins whose runs show other sources, as in readers of internal/core/suggest. */
const SHOW_OTHERS = ['docker', 'github'];

/** The name of a pipeline that will show other sources once its first run ends, or nothing when none is on its way. */
export async function readingFor(): Promise<string> {
	const res = await fetchApi('/ingestion/schedules?status=running&limit=100');
	if (!res.ok) return '';
	const running: { name: string; plugin_id: string; asset_count?: number }[] =
		(await res.json()).schedules ?? [];
	return running.find((p) => SHOW_OTHERS.includes(p.plugin_id) && !p.asset_count)?.name ?? '';
}

/** Suggests an ignored source again, for everyone. */
export async function restoreSuggestion(id: string): Promise<void> {
	const res = await fetchApi(`/ingestion/suggestions/${encodeURIComponent(id)}/restore`, {
		method: 'POST'
	});
	if (!res.ok && res.status !== 404) throw new Error(res.statusText);
}

/** Stops suggesting a source for everyone. One that is no longer suggested counts as done. */
export async function ignoreSuggestion(id: string): Promise<void> {
	const res = await fetchApi(`/ingestion/suggestions/${encodeURIComponent(id)}`, {
		method: 'DELETE'
	});
	if (!res.ok && res.status !== 404) throw new Error(res.statusText);
}
