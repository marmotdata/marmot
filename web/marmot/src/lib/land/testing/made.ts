import type { LandBody, PlaceBody } from '../body.ts';

/** Made-up lands for tests, in the shape the server answers with. Nothing in the console may import this. */

const seeded = (seed: number) => () => (seed = (seed * 16807) % 2147483647) / 2147483647;

const COMPANY: [name: string, things: number, depend: number, wrong: number, unknown: number][] = [
	['Orders', 21790, 45811, 45, 0.06],
	['Payments', 9120, 12040, 0, 0.04],
	['Risk', 3870, 912, 3, 0.1],
	['Customers', 14200, 30110, 0, 0.12],
	['Delivery', 7400, 2210, 0, 0.3],
	['Warehouse', 6020, 640, 12, 0.2],
	['Marketing', 11900, 96, 0, 0.55],
	['Support', 18400, 22, 0, 0.4],
	['Finance', 5200, 1180, 0, 0.05],
	['People', 1900, 8, 0, 0.18],
	['Suppliers', 2600, 210, 0, 0.35],
	['Web shop', 8800, 5400, 7, 0.09],
	['Search', 1200, 340, 0, 0.1],
	['stg_legacy', 4100, 0, 0, 0.8],
	['Pricing', 900, 2900, 0, 0.02],
	['Loyalty', 700, 41, 0, 0.15],
	['Returns', 1500, 510, 1, 0.12],
	['tmp', 2300, 0, 0, 0.95]
];
const WITHIN = [
	'Refunds',
	'Basket',
	'Invoices',
	'History',
	'Stock',
	'Forecasts',
	'Events',
	'Reports'
];

/** Height as the server works it out: a step for each ten times more that depends on it. */
export const heightOf = (depend: number): number => Math.log10(1 + depend) / 6;

function partsOf(id: string, things: number, depend: number, wrong: number, unknown: number) {
	const chance = seeded(id.length * 7919 + things);
	const shares = WITHIN.map(() => 0.15 + chance() ** 2);
	const all = shares.reduce((a, b) => a + b, 0);
	return shares.map((share, i): PlaceBody => {
		const n = Math.max(1, Math.round((share / all) * things));
		const on = i === 0 ? depend : Math.round(depend * share * 0.2);
		const bad = i === 0 ? wrong : 0;
		const known = Math.round(n * (1 - Math.min(1, unknown * (0.5 + chance()))));
		return {
			id: `${id}-${i}`,
			name: WITHIN[i],
			named_by: 'source',
			things: n,
			known,
			new: Math.round(n * 0.002 * chance()),
			wrong: bad,
			depend: on,
			height: heightOf(on),
			fog: 1 - known / n,
			...(bad ? { red: Math.min(1, 0.4 + bad / 60) } : {}),
			...(chance() > 0.8 ? { gold: 0.5 } : {})
		};
	});
}

/** A company with 18 places of eight parts each, and more that aren't listed. */
export function company(change: Partial<Record<string, Partial<PlaceBody>>> = {}): LandBody {
	const places = COMPANY.map(([name, things, depend, wrong, unknown], i): PlaceBody => {
		const id = `p${i}`;
		return {
			id,
			name,
			named_by: name.toLowerCase() === name ? 'source' : 'person',
			things,
			known: Math.round(things * (1 - unknown)),
			new: Math.round(things * 0.001),
			wrong,
			depend,
			height: heightOf(depend),
			fog: unknown,
			places: partsOf(id, things, depend, wrong, unknown),
			...change[id]
		};
	});
	const reach: LandBody['reach'] = {};
	const ties: LandBody['ties'] = [];
	places.forEach((p, i) => {
		const to = [1, 4, 7].map((step) => places[(i * 3 + step) % places.length]);
		reach[p.id] = p.depend
			? to
					.filter((q) => q !== p)
					.map((q, k): [string, number] => [
						`${q.id}/${q.id}-${k}`,
						Math.max(1, Math.round((p.depend as number) * [0.6, 0.3, 0.1][k]))
					])
			: [];
		if (p.depend && to[0] !== p) ties.push([p.id, to[0].id, 0.5]);
	});
	const sum = (key: 'things' | 'known' | 'new' | 'wrong') =>
		places.reduce((a, p) => a + (p[key] ?? 0), 0);
	return {
		state: 'ready',
		things: sum('things') + 4310 + 2204,
		known: sum('known') + 4310,
		new: sum('new'),
		wrong: sum('wrong'),
		reads: { health: true, need: true },
		places,
		more: { places: 41, things: 4310 },
		unsorted: 2204,
		ties,
		reach
	};
}

/** The inside of one of the company's places. */
export function insideOf(body: LandBody, id: string): LandBody | null {
	const place = body.places.find((p) => p.id === id);
	if (!place) return null;
	const { places = [], height: _height, fog: _fog, ...rest } = place;
	return { ...rest, id, places, reads: body.reads };
}

/** Only what the first server sends: places, how large they are and who named them. */
export function bare(body: LandBody): LandBody {
	const strip = ({ id, name, named_by, things, places }: PlaceBody): PlaceBody => ({
		id,
		name,
		named_by,
		things,
		...(places && { places: places.map(strip) })
	});
	const { state, things, more, unsorted, places } = body;
	return { state, things, more, unsorted, places: places.map(strip) };
}
