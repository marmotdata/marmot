import { m } from '#lib/paraglide/messages.js';
import { formatList, formatNumber } from '../utils/format.ts';
import { placeOf, type LandFile, type LandPlace } from './file.ts';

/** From this share on it's worth saying that much of a place isn't understood. */
const MISTY = 0.25;
/** Stands in for a bold part while its sentence is translated. */
const MARK = '\u0001';

/** A piece of a sentence. Bold ones are names, bad ones say what is wrong. */
export interface Piece {
	text: string;
	bold?: boolean;
	bad?: boolean;
}

/** A person's name for a place is its title. Any other is quoted, as it is only what a source or Marmot calls it. */
export function nameOf(place: Pick<LandPlace, 'name' | 'named_by'>): string {
	return place.named_by && place.named_by !== 'person'
		? m.land_quoted({ name: place.name })
		: place.name;
}

const counted = (count: number) => ({ count, formatted: formatNumber(count) });

/** How many things of a place Marmot doesn't understand, or undefined where that isn't known. */
export const unknownIn = ({ count }: Pick<LandPlace, 'count'>): number | undefined =>
	count.known === undefined ? undefined : count.things - count.known;

/** Where what depends on a place lies, most first. */
export function dependents(file: LandFile, id: string): { name: string; things: number }[] {
	const sums = new Map<string, number>();
	const names = new Map(file.places.map((p) => [p.id, nameOf(p)]));
	for (const [at, things] of file.reach[id] ?? []) {
		const name = names.get(placeOf(at));
		if (name) sums.set(name, (sums.get(name) ?? 0) + things);
	}
	return [...sums].map(([name, things]) => ({ name, things })).sort((a, b) => b.things - a.things);
}

/** Cuts a sentence round its bold names, which stand in it as marks. */
function pieces(sentence: string, names: string[]): Piece[] {
	return sentence.split(MARK).flatMap((text, i) => {
		const out: Piece[] = i ? [{ text: names[i - 1], bold: true }] : [];
		if (text) out.push({ text });
		return out;
	});
}

/** What is said of the whole level before anything is pointed at. */
export function sayLevel(file: LandFile): Piece[] {
	if (!file.reads.need) return [];
	const most = file.places
		.filter((p) => p.count.depend)
		.sort((a, b) => (b.count.depend ?? 0) - (a.count.depend ?? 0))
		.slice(0, 3);
	if (most.length === 0) return [];
	return pieces(m.land_say_most({ places: formatList(most.map(() => MARK)) }), most.map(nameOf));
}

/** What is said of one place: what it holds, what depends on it and what is wrong or not understood. */
export function sayPlace(file: LandFile, place: LandPlace): Piece[] {
	const { things, depend, inside, wrong } = place.count;
	const name = [nameOf(place)];
	const single = things === 1 && !!place.type;
	const out = pieces(
		single
			? m.land_say_single({ name: MARK, type: place.type as string })
			: m.land_say_holds({ name: MARK, ...counted(things) }),
		name
	);
	const say = (text: string, bad = false) => out.push({ text: ' ' }, { text, ...(bad && { bad }) });

	if (place.named_by === 'marmot') say(m.land_grouped());
	if (depend) say(sayDepend(file, place.id, depend));
	else if (depend === 0) say(m.land_say_depend_none());
	if (!depend && inside) say(m.land_say_inside(counted(inside)));
	if (wrong) say(single ? m.land_say_wrong_one() : m.land_say_wrong(counted(wrong)), true);
	const unknown = unknownIn(place) ?? 0;
	if (single && unknown) say(m.land_say_unknown_one());
	else if (unknown / things > MISTY)
		say(m.land_say_unknown({ percent: Math.round((unknown / things) * 100) }));
	return out;
}

function sayDepend(file: LandFile, id: string, depend: number): string {
	const where = dependents(file, id);
	if (where.length === 0) return m.land_say_depend_anywhere(counted(depend));
	const places = formatList(where.slice(0, 2).map((w) => w.name));
	const all = where.length <= 2 && !file.out?.[id]?.length;
	return all
		? m.land_say_depend({ places, ...counted(depend) })
		: m.land_say_depend_most({ places, ...counted(depend) });
}

/** The same for somebody who hears the names one after the other. */
export const readPlace = (file: LandFile, place: LandPlace): string =>
	sayPlace(file, place)
		.map((p) => p.text)
		.join('');
