import { m } from '#lib/paraglide/messages.js';
import type { LocationReason, LocationSuggestion, ModelConnection, ModelLocation } from './api.ts';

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

const reasons: Record<LocationReason, () => string> = {
	no_base_url: m.models_location_no_base_url,
	unreadable: m.models_location_unreadable,
	not_your_network: m.models_location_not_your_network,
	hosted_behind_local: m.models_location_hosted_behind_local,
	this_machine: m.models_location_this_machine,
	private_network: m.models_location_private_network,
	local_name: m.models_location_local_name,
	no_domain: m.models_location_no_domain
};

/** The line under the choice of where a model runs. The suggestion is for the address in the form and only ever words. A local address does not show that the model runs there, which is said once someone chooses Local. edited is set once the address or model is no longer the one the choice was saved for. */
export function locationHelp(
	location: ModelLocation | '',
	suggestion: LocationSuggestion | null,
	edited: boolean
): string {
	if (location && edited) return m.models_location_changed();
	if (location === 'local') return m.models_location_caution();
	if (location) return '';
	if (!suggestion) return m.models_location_private_means();
	// A reason newer than this page is shown in the server's words
	const reason = reasons[suggestion.location_reason_code]?.() ?? suggestion.location_reason;
	const looks =
		suggestion.location_suggested === 'local'
			? m.models_location_suggested_local({ reason })
			: m.models_location_suggested_external({ reason });
	return `${looks} ${m.models_location_private_means()}`;
}
