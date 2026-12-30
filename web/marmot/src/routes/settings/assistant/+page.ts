import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';

// How long conversations are kept is set with the models
export function load() {
	redirect(308, resolve('/settings/models') + '#conversations');
}
