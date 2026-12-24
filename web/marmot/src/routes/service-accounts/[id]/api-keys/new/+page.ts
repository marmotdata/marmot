import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';

// Keys are created in a blade on the service account page
export function load({ url }: { url: URL }) {
	// From the address as it was written, as a decoded part could hold another path or a query
	const id = url.pathname.slice(resolve('/').length).split('/')[1];
	redirect(308, `${resolve('/settings/service-accounts')}/${id}?create=1`);
}
