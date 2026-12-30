import type { Message } from '../assistant/api.ts';
import { inside, type LandFile } from './file.ts';
import type { Light } from './glow.ts';

/** Where a thing lies: the place, and the place within it where there is one. */
export interface Lying {
	id: string;
	place: string;
	inner?: string;
}

/** The ids that the newest answer names, in the order it named them. Asking again forgets the answer before. */
export function namedLast(messages: Message[]): string[] {
	const asked = messages.findLastIndex((msg) => msg.role === 'user');
	const steps = messages.slice(asked + 1).filter((msg) => msg.role === 'step');
	return [...new Set(steps.flatMap((msg) => msg.body.named ?? []))];
}

/** Lights where the things an answer names lie on the level that stands, in the order it names them, or nothing where none lies there. */
export function lightOn(file: LandFile, things: Lying[]): Light | null {
	const spots = new Map<string, number>();
	for (const thing of things) {
		const at = spotOf(file, thing);
		if (at) spots.set(at, (spots.get(at) ?? 0) + 1);
	}
	const [first] = spots.keys();
	return first ? { from: first, to: [...spots], named: true } : null;
}

/** The part of the ground a thing lies on, the smallest that is drawn. */
export function spotOf(file: LandFile, { id, place, inner }: Lying): string | null {
	const way = [place, inner, id].filter((step) => step !== undefined);
	const gone = file.at ? file.at.split('/') : [];
	if (gone.some((step, i) => step !== way[i])) return null;
	const [next, further] = way.slice(gone.length);
	const stands = file.places.find((p) => p.id === next);
	if (!stands) return null;
	return stands.parts?.some((p) => p.id === further) ? inside(next, further) : next;
}
