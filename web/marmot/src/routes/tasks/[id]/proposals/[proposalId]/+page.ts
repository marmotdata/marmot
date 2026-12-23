import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';
import type { PageLoad } from './$types';

// A change an agent asked for had this address before it got a page of its own; links in old notifications and messages still use it
export const load: PageLoad = ({ params, url }) => {
	redirect(308, resolve('/actions/[id]', { id: params.proposalId }) + url.search);
};
