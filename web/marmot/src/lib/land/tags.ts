/** Left, top, right and bottom in pixels. */
export type Box = [number, number, number, number];
/** How far above its foot a name stands, and how far aside as a share of its width. */
export type Slot = [up: number, aside: number];

/** A name to be put over its place. */
export interface Tag {
	key: string;
	/** The place it speaks of. Names of one place may cross each other's stems. */
	place: string;
	/** Where its stem touches the ground. */
	x: number;
	y: number;
	width: number;
	height: number;
	/** Lowest first. */
	rank: number;
	/** Waits until its place is pointed at. */
	waits?: boolean;
}

export interface Put {
	x: number;
	y: number;
	/** The length of the stem and where it starts under the name. */
	stem: number;
	foot: number;
	shown: boolean;
}

const SLOTS: Slot[] = [16, 30, 46, 64, 84].flatMap((up): Slot[] => [
	[up, 0],
	[up, -0.32],
	[up, 0.32]
]);

const hits = (a: Box, b: Box) => a[0] < b[2] && a[2] > b[0] && a[1] < b[3] && a[3] > b[1];

/** Puts each name where it stood if it still can, else in the first free spot over its place. None lies on another, on what is `taken` or over the edge; one without room is not shown. */
export function putTags(
	tags: Tag[],
	room: { width: number; height: number; inset: number },
	taken: Box[],
	stood: Map<string, Slot>
): Map<string, Put> {
	const boxes: { box: Box; place?: string; stem?: [number, number, number] }[] = taken.map(
		(box) => ({ box })
	);
	const out = new Map<string, Put>();
	for (const t of [...tags].sort((a, b) => a.rank - b.rank)) {
		const across = (aside: number) =>
			Math.max(
				room.inset,
				Math.min(room.width - t.width - room.inset, t.x - t.width / 2 + aside * t.width)
			);
		const old = stood.get(t.key);
		const slots = t.waits || t.y < 14 || t.y > room.height + 6 ? [] : old ? [old, ...SLOTS] : SLOTS;
		let put: Put | null = null;
		for (const slot of slots) {
			const x = across(slot[1]);
			const y = Math.max(2, t.y - slot[0] - t.height);
			const bottom = y + t.height;
			const box: Box = [x - 5, y - 1, x + t.width + 5, bottom + 2];
			const blocked = boxes.some(({ box: b, place, stem }) => {
				if (hits(box, b)) return true;
				if (stem && stem[0] > box[0] && stem[0] < box[2] && stem[1] < box[3] && stem[2] > box[1])
					return true;
				return place !== t.place && t.x > b[0] && t.x < b[2] && bottom < b[1] && t.y > b[3];
			});
			if (blocked) continue;
			boxes.push({ box, place: t.place, stem: [t.x, bottom, t.y] });
			stood.set(t.key, slot);
			put = { x, y, stem: t.y - bottom, foot: t.x - x, shown: true };
			break;
		}
		out.set(
			t.key,
			put ?? { x: across(0), y: Math.max(2, t.y - 36), stem: 0, foot: 0, shown: false }
		);
	}
	return out;
}
