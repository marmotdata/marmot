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
