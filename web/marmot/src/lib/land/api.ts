import { fetchApi } from '#lib/api.ts';
import { m } from '#lib/paraglide/messages.js';
import { formatNumber } from '#lib/utils/format.ts';
import type { Lying } from './answer.ts';
import { filing, type LandBody } from './body.ts';
import { above, type LandFile } from './file.ts';
import type { HealthReport } from './health.ts';
import { inPieces } from './pieces.ts';

/** Under this many places or things a table says more than a land would. */
const PLACES = 4;
const THINGS = 50;

/** Whether there is enough to walk between. */
export const worthDrawing = (file: LandFile): boolean =>
	file.places.length >= PLACES && file.whole >= THINGS;

/** Reads the levels of the land and keeps the ones read last, as going in needs the way there too. */
export class LandReader {
	#files = new Map<string, LandFile>();
	/** What the server called each answer, to be told when it is still the same. */
	#tags = new Map<string, string>();
	/** Whether this person sees more than places are worked out for. */
	tooMany = false;
	/** Whether the server is still placing things for the first time, so that asking again soon tells more. */
	working = false;

	/** One level, or null where there is none or it isn't worked out yet. */
	async read(at: string, fresh = false): Promise<LandFile | null> {
		const known = this.#files.get(at);
		if (known && !fresh) return known;
		const way = at ? await this.read(above(at)) : null;
		if (at && !way) return null;
		const id = at.split('/').at(-1);
		const tag = known && this.#tags.get(at);
		const res = await fetchApi(id ? `/land/${encodeURIComponent(id)}?limit=18` : '/land', {
			headers: tag ? { 'If-None-Match': tag } : {}
		});
		if (known && res.status === 304) return known;
		if (res.status === 404) return null;
		if (!res.ok) throw new Error(res.statusText);
		const body = (await res.json()) as LandBody;
		if (!at) {
			this.tooMany = body.state === 'too_many';
			this.working = !!body.working;
		}
		if (body.state && body.state !== 'ready') return null;
		const file = await inPieces(
			filing(body, at, way, {
				more: (places) => m.land_more_places({ formatted: formatNumber(places) }),
				unsorted: m.land_unsorted()
			})
		);
		this.#files.set(at, file);
		this.#tags.set(at, res.headers.get('ETag') ?? '');
		return file;
	}
}

/** Where these things lie, in the order asked. Whatever is gone, hidden or in no place isn't told of. */
export async function whereLie(ids: string[]): Promise<Lying[]> {
	const asked = new URLSearchParams({ ids: ids.slice(0, 100).join(',') });
	const res = await fetchApi(`/land/where?${asked}`).catch(() => null);
	return res?.ok ? ((await res.json()) as { things: Lying[] }).things : [];
}

/** Remembers where things lie until the land changes, in which they may move. */
export class Whereabouts {
	#lying = new Map<string, Lying>();

	async find(ids: string[]): Promise<Lying[]> {
		const lying = this.#lying;
		const unknown = ids.filter((id) => !lying.has(id));
		if (unknown.length) for (const thing of await whereLie(unknown)) lying.set(thing.id, thing);
		return ids.flatMap((id) => lying.get(id) ?? []);
	}

	forget(): void {
		this.#lying = new Map();
	}
}

/** What is known of health, or null where it couldn't be found out. */
export async function readHealth(): Promise<HealthReport | null> {
	const res = await fetchApi('/health-statements?limit=1').catch(() => null);
	if (res?.status === 404) return { state: 'not_read', total: 0 };
	return res?.ok ? ((await res.json()) as HealthReport) : null;
}
