import { arranging } from './arrange.ts';
import { inside, type LandCount, type LandFile, type LandPart, type LandPlace } from './file.ts';
import { HALF, INNER } from './ground.ts';
import { atOnce, type Pieces } from './pieces.ts';

/** What GET /land and GET /land/{id} answer. Everything that isn't known yet is left out. */
export interface LandBody {
	state?: 'ready' | 'pending' | 'too_many';
	/** There are things that were never placed yet. */
	working?: boolean;
	id?: string;
	name?: string;
	rule?: LandFile['rule'];
	things: number;
	known?: number;
	new?: number;
	wrong?: number;
	places: PlaceBody[];
	more?: { places: number; things: number };
	unsorted?: number;
	members?: ThingBody[];
	reads?: { health?: boolean; need?: boolean };
	ties?: LandFile['ties'];
	reach?: Record<string, [string, number][]>;
	out?: Record<string, [string, number][]>;
}

export interface PlaceBody extends Marks, Partial<LandCount> {
	id: string;
	name: string;
	named_by?: LandPlace['named_by'];
	things: number;
	places?: PlaceBody[];
}

interface ThingBody extends Marks, Partial<LandCount> {
	id: string;
	name: string;
	type: string;
	mrn: string;
}

interface Marks {
	x?: number;
	y?: number;
	r?: number;
	height?: number;
	relief?: number;
	fog?: number;
	gold?: number;
	red?: number;
}

/** The places that stand for the ones not listed and for the things in none. */
export const MORE = 'more';
export const UNSORTED = 'unsorted';

/** Words for the two places that are nobody's. */
export interface Rest {
	more: (places: number) => string;
	unsorted: string;
}

type Piece = PlaceBody & { type?: string; mrn?: string; single?: boolean };

/** Turns the server's answer into the file of a level. Until the server keeps where places lie they are laid here. */
export const fileOf = (...given: Parameters<typeof filing>): LandFile => atOnce(filing(...given));

/** The same in pieces. */
export function* filing(
	body: LandBody,
	at: string,
	way: LandFile | null,
	words: Rest
): Pieces<LandFile> {
	const pieces = piecesOf(body, words);
	const level = yield* lay(pieces, body.ties);
	const within: Lies[][] = [];
	for (const p of pieces) {
		within.push(yield* lay(p.places ?? []));
		yield;
	}
	return {
		at,
		trail: way
			? [...way.trail, { id: body.id ?? '', name: body.name ?? '' }]
			: [{ id: '', name: '' }],
		rule: body.rule,
		whole: way?.whole ?? body.things,
		count: countOf(body),
		rest: body.places.length === 0 ? restOf(body, pieces) : undefined,
		reads: { health: !!body.reads?.health, need: !!body.reads?.need },
		places: pieces.map((p, i): LandPlace => {
			const lies = level[i];
			const parts = (p.places ?? []).map((q): Piece => q);
			const [kx, ky] = [(lies.r * INNER) / HALF.x, (lies.r * INNER) / HALF.z];
			const laid = within[i];
			return {
				...marksOf(p),
				...lies,
				id: p.id,
				name: p.name,
				named_by: p.named_by,
				type: p.type,
				mrn: p.mrn,
				open: !p.single,
				count: countOf(p),
				parts: parts.map((q, j): LandPart => ({
					...marksOf(q),
					id: q.id,
					name: q.name,
					count: countOf(q),
					x: lies.x + laid[j].x * kx,
					y: lies.y + laid[j].y * ky,
					r: laid[j].r * Math.sqrt(kx * ky)
				}))
			};
		}),
		ties: body.ties ?? [],
		reach: body.reach ?? {},
		out: body.out
	};
}

function piecesOf(body: LandBody, words: Rest): Piece[] {
	const { more, unsorted, members = [] } = body;
	if (body.places.length === 0)
		return members.map((t) => ({
			...t,
			things: 1,
			known: t.fog === undefined ? undefined : 1 - t.fog,
			places: [],
			single: true
		}));
	const out: Piece[] = [...body.places];
	if (more?.places)
		out.push({ id: MORE, name: words.more(more.places), things: more.things, single: true });
	// Things in no place are the one thing the server knows it doesn't understand
	if (unsorted)
		out.push({
			id: UNSORTED,
			name: words.unsorted,
			things: unsorted,
			known: 0,
			fog: 1,
			single: true
		});
	return out;
}

const restOf = (body: LandBody, drawn: Piece[]) =>
	Math.max(0, body.things - drawn.reduce((sum, p) => sum + p.things, 0)) || undefined;

function countOf(p: Partial<LandCount> & { things: number }): LandCount {
	const { things, known, new: fresh, wrong, depend, inside: within } = p;
	return { things, known, new: fresh, wrong, depend, inside: within };
}

function marksOf({ height, relief, fog, gold, red }: Marks): Omit<Marks, 'x' | 'y' | 'r'> {
	return { height, relief, fog, gold, red };
}

type Lies = { x: number; y: number; r: number };

function* lay(pieces: Piece[], ties: LandBody['ties'] = []): Pieces<Lies[]> {
	if (pieces.every((p) => p.x !== undefined && p.y !== undefined && p.r !== undefined))
		return pieces.map((p) => ({ x: p.x as number, y: p.y as number, r: p.r as number }));
	const near = new Map(
		ties.flatMap(([a, b, v]) => [[inside(a, b), v] as const, [inside(b, a), v]])
	);
	return yield* arranging(
		pieces.map((p) => p.things),
		(i, j) => near.get(inside(pieces[i].id, pieces[j].id)) ?? 0,
		pieces.map((p) => p.height ?? 0)
	);
}
