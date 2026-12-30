import { fetchApi } from '#lib/api.ts';
import type { AssetLinks } from './links.ts';

export async function getAssetLinks(id: string): Promise<AssetLinks> {
	const response = await fetchApi(`/assets/links/${encodeURIComponent(id)}`);
	if (!response.ok) throw new Error(String(response.status));
	return response.json();
}

/** Says where the asset's source runs, or takes it back with an empty scope. */
export async function sayPlace(id: string, scope: string): Promise<AssetLinks> {
	const response = await fetchApi(`/assets/links/${encodeURIComponent(id)}/place`, {
		method: 'PUT',
		body: JSON.stringify({ scope })
	});
	if (!response.ok) throw new Error(String(response.status));
	return response.json();
}
