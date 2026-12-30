import { fetchApi } from '#lib/api.ts';
import { m } from '#lib/paraglide/messages.js';
import { formatNumber } from '#lib/utils/format.ts';
import { fileOf, type LandBody } from './body.ts';
import { above, type LandFile } from './file.ts';

/** Under this many places or things a table says more than a land would. */
const PLACES = 4;
const THINGS = 50;

/** Whether there is enough to walk between. */
export const worthDrawing = (file: LandFile): boolean =>
	file.places.length >= PLACES && file.whole >= THINGS;

/** Reads the levels of the land and keeps the ones read last, as going in needs the way there too. */
export class LandReader {
	#files = new Map<string, LandFile>();

	/** One level, or null where there is none or it isn't worked out yet. */
	async read(at: string, fresh = false): Promise<LandFile | null> {
		const known = this.#files.get(at);
		if (known && !fresh) return known;
		const way = at ? await this.read(above(at)) : null;
		if (at && !way) return null;
		const id = at.split('/').at(-1);
		const res = await fetchApi(id ? `/land/${encodeURIComponent(id)}?limit=18` : '/land');
		if (res.status === 404) return null;
		if (!res.ok) throw new Error(res.statusText);
		const body = (await res.json()) as LandBody;
		if (body.state && body.state !== 'ready') return null;
		// Laying the places out is a piece of work of its own
		await new Promise((resolve) => setTimeout(resolve));
		const file = fileOf(body, at, way, {
			more: (places) => m.land_more_places({ formatted: formatNumber(places) }),
			unsorted: m.land_unsorted()
		});
		this.#files.set(at, file);
		return file;
	}
}
