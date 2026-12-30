import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';
import type { PageLoad } from './$types';

// Agents had this address before; links in old notifications and messages still use it
export const load: PageLoad = ({ url }) => {
	// From the address as it was written, as a decoded part could hold another path or a query
	const rest = url.pathname.slice(`${resolve('/')}tasks`.length).replace(/\/$/, '');
	redirect(308, resolve('/agents') + rest + url.search);
};
