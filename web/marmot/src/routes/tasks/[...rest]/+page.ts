import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';
import type { PageLoad } from './$types';

// Agents had this address before; links in old notifications and messages still use it
export const load: PageLoad = ({ params, url }) => {
	const rest = params.rest ? `/${params.rest}` : '';
	redirect(308, resolve('/agents') + rest + url.search);
};
