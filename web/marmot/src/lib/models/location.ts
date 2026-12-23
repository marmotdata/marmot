import { m } from '#lib/paraglide/messages.js';
import type { ModelConnection, ModelLocation } from './api.ts';

export const locations: { value: ModelLocation; label: () => string; help: () => string }[] = [
	{ value: 'local', label: m.models_location_local, help: m.models_location_local_help },
	{ value: 'private', label: m.models_location_private, help: m.models_location_private_help },
	{ value: 'external', label: m.models_location_external, help: m.models_location_external_help }
];

/** Where a model runs, as someone declared it, or nothing when nobody has. */
export const locationName = (location: ModelLocation | undefined): string =>
	locations.find((l) => l.value === location)?.label() ?? '';

/** The model and, once declared, where it runs: "qwen3 · Local". */
export const modelAndLocation = (c: Pick<ModelConnection, 'model' | 'location'>): string =>
	[c.model, locationName(c.location)].filter(Boolean).join(' · ');

/** The line under the choice of where a model runs. The server's suggestion is for the saved address and model, so it goes once either is edited, and it is only ever words: a local address does not show that the model runs there. */
export function locationHelp(
	saved:
		| Pick<ModelConnection, 'base_url' | 'model' | 'location_suggested' | 'location_reason'>
		| null
		| undefined,
	form: { baseURL: string; model: string; location: ModelLocation | '' }
): string {
	const edited =
		!!saved && (saved.base_url !== form.baseURL.trim() || saved.model !== form.model.trim());
	if (edited && form.location) return m.models_location_changed();
	const reason = saved?.location_reason;
	if (form.location === 'local') return m.models_location_caution();
	if (form.location || edited || !reason) return m.models_location_help();
	return saved.location_suggested === 'local'
		? `${m.models_location_suggested_local({ reason })} ${m.models_location_caution()}`
		: m.models_location_suggested_external({ reason });
}
