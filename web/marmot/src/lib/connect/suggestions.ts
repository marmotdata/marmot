import { fetchApi } from '#lib/api.ts';

/** A source Marmot has seen that no pipeline reads. `config` holds the plugin's settings for its address and nothing else. */
export interface SourceSuggestion {
	id: string;
	plugin_id: string;
	name: string;
	icon?: string;
	address: string;
	config: Record<string, string | number>;
	/** `image` is set when it is not one the makers of the source publish. */
	seen: { kind: string; name: string; host: string; image?: string };
}

export async function listSuggestions(
	limit = 100
): Promise<{ suggestions: SourceSuggestion[]; total: number }> {
	const res = await fetchApi(`/ingestion/suggestions?limit=${limit}`);
	if (!res.ok) throw new Error(res.statusText);
	const data = await res.json();
	return { suggestions: data.suggestions ?? [], total: data.total ?? 0 };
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
