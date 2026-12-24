import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';
import type { PageLoad } from './$types';

// A change an agent asked for had this address before it got a page of its own; links in old notifications and messages still use it
export const load: PageLoad = ({ url }) => {
	// From the address as it was written, as a decoded part could hold another path or a query
	const id = url.pathname.slice(resolve('/').length).split('/')[3];
	redirect(308, `${resolve('/actions')}/${id}${url.search}`);
};
