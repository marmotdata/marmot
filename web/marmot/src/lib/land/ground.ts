import type { LandFile, LandPart, LandPlace } from './file.ts';
import { atOnce, type Pieces } from './pieces.ts';

/** Half the width and depth of the land in the file. */
export const HALF = { x: 1.42, z: 1.05 };

/** How far into a place its own land reaches, seen from outside. */
export const INNER = 0.66;
/** Up to this many things each one is a dot. In larger lands only what is wrong has a light. */
const EVERY_THING = 1500;
/** How wide the edge of mist is softened. */
const SOFT = 0.04;
/** The angle that spreads points evenly round a middle. */
const GOLDEN = 2.39996;

export function smoothstep(from: number, to: number, v: number): number {
	const t = v <= from ? 0 : v >= to ? 1 : (v - from) / (to - from);
	return t * t * (3 - 2 * t);
}

/** Gives each point of a line the mean of those within `reach`. */
function soften(of: Float32Array, start: number, step: number, count: number, reach: number) {
	const was = Float32Array.from({ length: count }, (_, i) => of[start + i * step]);
	let sum = 0;
	for (let i = -reach; i < count; i++) {
		sum += was[i + reach] ?? 0;
		sum -= was[i - reach - 1] ?? 0;
		if (i < 0) continue;
		const wide = Math.min(count - 1, i + reach) - Math.max(0, i - reach) + 1;
		of[start + i * step] = sum / wide;
	}
}

/** A hill, or a whole place that has none inside it. */
export interface Cell {
	/** place, or place/part. */
	at: string;
	part: LandPart;
	place: Lying;
	x: number;
	z: number;
	r: number;
	/** How high it stands within its place, 0 to 1. */
	share: number;
}

/** A place where it lies on this window's ground. */
export interface Lying {
	id: string;
	place: LandPlace;
	index: number;
	x: number;
	z: number;
	r: number;
	height: number;
	/** The size of its own land beside the whole, for going in. */
	inner: [number, number];
	cells: Cell[];
	/** Its summit, where its name stands. */
	peak: { x: number; z: number; y: number };
}

export interface Dot {
	x: number;
	z: number;
	size: number;
	known: boolean;
	fresh: boolean;
	heat: number;
	cell: Cell;
}

export interface Ground {
	file: LandFile;
	places: Lying[];
	cells: Cell[];
	/** Cells by their address. */
	at: Map<string, Cell>;
	/** Places by their id. */
	by: Map<string, Lying>;
	dots: Dot[];
	/** Patches of mist: x, z, how thick, and a number that sets each one apart. */
	mist: [number, number, number, number][];
	/** Height, its slope both ways, and how surely there is land. */
	shape: Float32Array;
	/** Mist, red, gold, and the furrow between two places. */
	marks: Float32Array;
	columns: number;
	rows: number;
	half: { x: number; z: number };
	heightAt(x: number, z: number): number;
}

/** Shapes the ground from one file and nothing else. Each part of it is worked out only from what lies there, so a change in one place leaves the rest as it was. */
export const shapeGround = (...given: Parameters<typeof shaping>): Ground =>
	atOnce(shaping(...given));

/** The same in pieces. */
export function* shaping(
	file: LandFile,
	half: { x: number; z: number },
	columns: number,
	rows: number
): Pieces<Ground> {
	const kx = half.x / HALF.x;
	const kz = half.z / HALF.z;
	const kr = Math.sqrt(kx * kz) * (kx < 1 ? 0.98 : 1);
	const size = columns * rows;
	const stepX = (2 * half.x) / (columns - 1);
	const stepZ = (2 * half.z) / (rows - 1);

	const places = file.places.map((p, i) => lie(p, i, kx, kz, kr, half));
	const cells = places.flatMap((p) => p.cells);
	const at = new Map(cells.map((c) => [c.at, c]));
	const by = new Map(places.map((p) => [p.id, p]));

	/** Every point of the grid within `reach` of a spot, with the square of its distance. */
	const near = (x: number, z: number, reach: number, each: (q: number, d2: number) => void) => {
		const i0 = Math.max(0, Math.ceil((x - reach + half.x) / stepX));
		const i1 = Math.min(columns - 1, Math.floor((x + reach + half.x) / stepX));
		const j0 = Math.max(0, Math.ceil((z - reach + half.z) / stepZ));
		const j1 = Math.min(rows - 1, Math.floor((z + reach + half.z) / stepZ));
		for (let j = j0; j <= j1; j++)
			for (let i = i0; i <= i1; i++) {
				const dx = i * stepX - half.x - x;
				const dz = j * stepZ - half.z - z;
				const d2 = dx * dx + dz * dz;
				if (d2 < reach * reach) each(j * columns + i, d2);
			}
	};

	// Whose ground it is. A high place's slope ends where a low neighbour begins, or that one would look high too
	const first = new Float32Array(size);
	const second = new Float32Array(size);
	const owner = new Int16Array(size).fill(-1);
	for (const p of places) {
		near(p.x, p.z, p.r * 2.4, (q, d2) => {
			const v = Math.exp(-d2 / (p.r * p.r));
			if (v > first[q]) {
				second[q] = first[q];
				first[q] = v;
				owner[q] = p.index;
			} else if (v > second[q]) second[q] = v;
		});
		yield;
	}

	// Heights are summed as fourth powers, so that the higher of two slopes wins and no edge shows
	const height = new Float32Array(size);
	const land = new Float32Array(size);
	const field = new Float32Array(size);
	for (const p of places) {
		raise(p);
		yield;
	}
	for (const [i, j, near01] of file.ties) {
		range(by.get(i), by.get(j), near01);
		yield;
	}

	function raise(p: Lying) {
		const rr = p.r * p.r;
		const reach = p.r * 2.4;
		const own: [number, number][] = [];
		near(p.x, p.z, reach, (q, d2) => {
			const u = Math.sqrt(d2) / p.r;
			const fade = 1 - d2 / (reach * reach);
			field[q] = (p.cells.length > 8 ? 0.5 : 0.8) * Math.exp(-2.5 * Math.sqrt(u * u + 0.03)) * fade;
			land[q] += 0.8 * Math.exp((-1.9 * d2) / rr) * fade;
			own.push([q, Math.exp(-d2 / rr) / first[q]]);
		});
		for (const c of p.cells) {
			if (!c.share) continue;
			const cc = c.r * c.r;
			const off = Math.min(1, ((c.x - p.x) ** 2 + (c.z - p.z) ** 2) / rr);
			near(c.x, c.z, c.r * 2.6, (q, d2) => {
				const u = Math.sqrt(d2) / c.r;
				const fade = 1 - d2 / (cc * 6.76);
				field[q] +=
					0.75 * c.share * (1 - 0.6 * off) * Math.exp(-2.7 * Math.sqrt(u * u + 0.03)) * fade;
				land[q] += 0.5 * Math.exp((-2.1 * d2) / cc) * fade;
			});
		}
		let most = 1e-6;
		for (const [q, mine] of own) most = Math.max(most, (field[q] *= smoothstep(0.04, 0.8, mine)));
		for (const [q] of own) {
			height[q] += ((field[q] / most) * p.height) ** 4;
			field[q] = 0;
		}
		for (const c of p.cells) {
			const relief = c.part.relief ?? 0;
			if (!relief) continue;
			const w = Math.max(0.1, c.r * 1.35);
			near(c.x, c.z, w * 1.7, (q, d2) => {
				height[q] += (relief * Math.exp((-1.5 * d2) / (w * w)) * (1 - d2 / (w * w * 2.89))) ** 4;
			});
		}
	}

	// Land rises between two places by the links they share, so that what belongs together is one range
	function range(a: Lying | undefined, b: Lying | undefined, nearness: number) {
		const f = Math.min(1, nearness * 1.5);
		if (!a || !b || f < 0.22) return;
		if (Math.hypot(a.x - b.x, a.z - b.z) > (a.r + b.r) * 1.7) return;
		const w = 0.07 + 0.1 * f;
		const top = 0.42 * f * Math.min(a.height, b.height);
		for (let k = 1; k < 10; k++) {
			const t = k / 10;
			near(a.x + (b.x - a.x) * t, a.z + (b.z - a.z) * t, w * 2.4, (q, d2) => {
				const e = Math.exp((-2 * d2) / (w * w)) * (1 - d2 / (w * w * 5.76));
				land[q] = Math.max(land[q], land[q] * 0.6 + 0.6 * f * e);
				height[q] += (top * e) ** 4 * 0.5;
			});
		}
	}

	const shape = new Float32Array(size * 4);
	const marks = new Float32Array(size * 4);
	const weight = new Float32Array(size);
	const misty = new Float32Array(size);
	const around = new Float32Array(size);
	for (const c of cells) {
		yield;
		const w = Math.max(0.1, c.r * 0.9);
		near(c.x, c.z, w * 2.6, (q, d2) => {
			const v = Math.exp((-2.2 * d2) / (w * w)) * (1 - d2 / (w * w * 6.76));
			around[q] = Math.max(around[q], v);
			weight[q] += c.r * c.r * v;
			misty[q] += c.r * c.r * v * (c.part.fog ?? 0);
		});
		const { red = 0, gold = 0 } = c.part;
		if (!red && !gold) continue;
		const r = Math.max(0.09, Math.min(0.2, c.r * 0.95));
		near(c.x, c.z, r * 1.5, (q, d2) => {
			const v = Math.exp((-2.6 * d2) / (r * r)) * (1 - d2 / (r * r * 2.25));
			marks[q * 4 + 1] += red * v;
			marks[q * 4 + 2] += gold * v;
		});
	}
	for (let q = 0; q < size; q++) {
		if (q % 4096 === 0) yield;
		height[q] = height[q] ** 0.25 * smoothstep(0.12, 0.8, land[q]);
		shape[q * 4] = height[q];
		shape[q * 4 + 3] = smoothstep(0.16, 0.62, land[q]);
		// How misty it is, which fades where no place is near
		misty[q] =
			around[q] > 0
				? smoothstep(0.12, 0.8, misty[q] / weight[q]) * smoothstep(0, 0.001, around[q])
				: 0;
		marks[q * 4 + 1] = Math.min(1, marks[q * 4 + 1]);
		marks[q * 4 + 2] = Math.min(1, marks[q * 4 + 2]);
		// Only on low ground, as hills part two places by themselves
		marks[q * 4 + 3] =
			second[q] > 0.06
				? (1 - smoothstep(0.02, 0.13, (first[q] - second[q]) / first[q])) *
					(1 - smoothstep(0.05, 0.13, height[q]))
				: 0;
	}
	yield;
	// Mist that ends within a few points reads as a border
	const [softX, softZ] = [stepX, stepZ].map((step) => Math.max(1, Math.round(SOFT / step)));
	for (let pass = 0; pass < 2; pass++) {
		for (let j = 0; j < rows; j++) soften(misty, j * columns, 1, columns, softX);
		yield;
		for (let i = 0; i < columns; i++) soften(misty, i, columns, rows, softZ);
		yield;
	}
	for (let q = 0; q < size; q++) marks[q * 4] = misty[q];
	for (let j = 1; j < rows - 1; j++)
		for (let i = 1; i < columns - 1; i++) {
			const q = j * columns + i;
			shape[q * 4 + 1] = (height[q + 1] - height[q - 1]) / (2 * stepX);
			shape[q * 4 + 2] = (height[q + columns] - height[q - columns]) / (2 * stepZ);
		}

	const heightAt = (x: number, z: number): number => {
		const u = (x + half.x) / stepX;
		const v = (z + half.z) / stepZ;
		const i = Math.floor(u);
		const j = Math.floor(v);
		if (i < 0 || j < 0 || i >= columns - 1 || j >= rows - 1) return 0;
		const q = j * columns + i;
		const a = u - i;
		const b = v - j;
		return (
			(height[q] * (1 - a) + height[q + 1] * a) * (1 - b) +
			(height[q + columns] * (1 - a) + height[q + columns + 1] * a) * b
		);
	};

	yield;
	// Flat ground has no summit: its name stays at the middle, or a neighbour's new slope would drag it about
	for (const p of places) {
		let best = -1;
		if (p.height)
			near(p.x, p.z, p.r * (p.cells.some((c) => c.share) ? 1 : 0.4), (q, d2) => {
				const v = height[q] - d2 * 0.02;
				if (v <= best || owner[q] !== p.index) return;
				best = v;
				p.peak.x = (q % columns) * stepX - half.x;
				p.peak.z = Math.floor(q / columns) * stepZ - half.z;
			});
		p.peak.y = heightAt(p.peak.x, p.peak.z);
	}

	return {
		file,
		places,
		cells,
		at,
		by,
		dots: scatter(file, cells),
		mist: patches(cells),
		shape,
		marks,
		columns,
		rows,
		half,
		heightAt
	};
}

function lie(
	place: LandPlace,
	index: number,
	kx: number,
	kz: number,
	kr: number,
	half: { x: number; z: number }
): Lying {
	const x = place.x * kx;
	const z = place.y * kz;
	const r = place.r * kr;
	const p: Lying = {
		id: place.id,
		place,
		index,
		x,
		z,
		r,
		height: place.height ?? 0,
		inner: [(r * INNER) / half.x, (r * INNER) / half.z],
		cells: [],
		peak: { x, z, y: 0 }
	};
	const parts = place.parts ?? [];
	if (parts.length === 0) {
		p.cells = [{ at: p.id, part: place, place: p, x, z, r: r * 0.8, share: 0 }];
		return p;
	}
	// A handful of single things has no hills of its own: the place rises as one
	const hilly = parts.length > 9 || parts.some((q) => q.count.things > 1);
	const top = Math.max(1e-6, ...parts.map((q) => q.height ?? 0));
	p.cells = parts.map((q) => ({
		at: `${p.id}/${q.id}`,
		part: q,
		place: p,
		x: x + (q.x - place.x) * kx,
		z: z + (q.y - place.y) * kz,
		r: q.r * kr,
		share: hilly ? (q.height ?? 0) / top : 0
	}));
	return p;
}

function scatter(file: LandFile, cells: Cell[]): Dot[] {
	const dots: Dot[] = [];
	for (const c of cells) {
		const { things, known = things, new: fresh = 0, wrong = 0 } = c.part.count;
		if (file.whole > EVERY_THING) {
			const heat = c.part.red ?? 0;
			if (heat > 0.25)
				dots.push({ x: c.x, z: c.z, size: 2, known: true, fresh: false, heat, cell: c });
			continue;
		}
		// Spread over steps that grow by half, so that one more thing doesn't move the others
		let room = 1;
		while (room < things) room = Math.ceil(room * 1.5) + 1;
		for (let i = 0; i < things; i++) {
			const turn = i * GOLDEN + c.x * 9;
			const d = c.r * 0.8 * Math.sqrt((i + (things > 1 ? 0.3 : 0)) / room);
			dots.push({
				x: c.x + Math.cos(turn) * d,
				z: c.z + Math.sin(turn) * d,
				size: file.count.things < 60 ? 4 : 2.9,
				known: i < known,
				fresh: i >= wrong && i < wrong + fresh,
				heat: i < wrong ? 0.7 : 0,
				cell: c
			});
		}
	}
	return dots;
}

function patches(cells: Cell[]): Ground['mist'] {
	const out: Ground['mist'] = [];
	for (const c of cells) {
		const fog = c.part.fog ?? 0;
		if (fog <= 0.3) continue;
		const n = 1 + Math.round(Math.min(6, (c.r * c.r) / 0.012));
		for (let i = 0; i < n; i++) {
			const turn = i * GOLDEN + c.z * 7;
			const d = c.r * 0.8 * Math.sqrt(i / n);
			out.push([
				c.x + Math.cos(turn) * d,
				c.z + Math.sin(turn) * d,
				fog,
				Math.abs(c.x * 31 + i * 0.618) % 1
			]);
		}
	}
	return out;
}
