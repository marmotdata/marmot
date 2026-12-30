import { placeOf, type LandFile } from './file.ts';
import type { Cell, Ground, Lying } from './ground.ts';

/** The grid the light is kept on: when it arrives, how bright, and where it comes from. */
export const GLOW = { columns: 150, rows: 80 };
/** At most this many motes fly at once. */
const MOTES = 420;
const WAYS = 6;
const GOLDEN = 2.39996;
/** How long the light waits before the next thing an answer names, and at most for the last. */
const NEXT = 0.45;
const LAST = 2.6;

/** What to light: where from, and where to with how many things. */
export interface Light {
	from: string;
	to: [at: string, things: number][];
	/** Places outside this level, as spots at its edge. */
	away?: { x: number; z: number; things: number }[];
	/** The ways to draw where they don't all start at `from`. */
	ways?: [from: string, to: string, things: number][];
	/** Lights what an answer names, one after another in its order. Nothing flies or is drawn between them, as the order says nothing of what leads to what. */
	named?: boolean;
}

export interface Mote {
	from: [number, number];
	to: [number, number];
	start: number;
	lasts: number;
}

/** A line over the ground. Its width says how many, in steps of ten. */
export interface Way {
	from: [number, number];
	to: [number, number];
	width: number;
	bend: number;
	dotted: boolean;
	start: number;
}

export interface Glow {
	source: [number, number];
	field: Float32Array;
	motes: Mote[];
	ways: Way[];
	/** When the light reaches each dot of the ground, or -1. */
	dots: number[];
	/** How many things each place has in it. */
	lit: Map<string, number>;
}

interface Spot {
	x: number;
	z: number;
	r: number;
	things: number;
}

/** Works out the light that goes from one place to what depends on it. */
export function glowFrom(ground: Ground, light: Light): Glow | null {
	const place = ground.by.get(light.from);
	const cell = ground.at.get(light.from);
	const self = place ?? cell;
	if (!self) return null;
	const source: [number, number] = place ? [place.peak.x, place.peak.z] : [self.x, self.z];

	const { columns, rows } = GLOW;
	const { half } = ground;
	const field = new Float32Array(columns * rows * 4);
	const sum = new Float32Array(columns * rows);
	const near = (x: number, z: number, reach: number, each: (q: number, d2: number) => void) => {
		for (let j = 0; j < rows; j++) {
			const dz = (j / (rows - 1)) * 2 * half.z - half.z - z;
			if (Math.abs(dz) >= reach) continue;
			for (let i = 0; i < columns; i++) {
				const dx = (i / (columns - 1)) * 2 * half.x - half.x - x;
				const d2 = dx * dx + dz * dz;
				if (d2 < reach * reach) each(j * columns + i, d2);
			}
		}
	};

	const most = Math.max(1, ...light.to.map(([, n]) => n));
	// Each mote is one thing, or a share of many
	const share = (n: number) =>
		Math.max(1, Math.min(14, Math.round(most < 40 ? n : (n / most) * 14)));
	const lit = new Map<string, number>();
	const arrives = new Map<string, { time: number; left: number }>();
	const motes: Mote[] = [];
	const fly = (to: [number, number], start: number, lasts: number) => {
		if (motes.length < MOTES) motes.push({ from: source, to, start, lasts });
	};

	const step = Math.min(NEXT, LAST / light.to.length);
	for (const [i, [at, things]] of light.to.entries()) {
		const spot = spotOf(ground, at);
		if (!spot) continue;
		lit.set(placeOf(at), (lit.get(placeOf(at)) ?? 0) + things);
		const d = Math.hypot(spot.x - source[0], spot.z - source[1]);
		const time = light.named ? i * step : 0.15 + d * 1.05;
		arrives.set(at, { time, left: things });
		const lasts = 0.7 + d * 0.6;
		const n = light.named ? 0 : share(things);
		for (let j = 0; j < n; j++) {
			const r = spot.r * 0.6 * Math.sqrt(j / n);
			const to: [number, number] = [
				spot.x + Math.cos(j * GOLDEN) * r,
				spot.z + Math.sin(j * GOLDEN) * r
			];
			fly(to, Math.max(0, time - 0.75 - d * 0.6) + ((j * 0.618) % 1) * 0.7, lasts);
		}
		const bright = light.named ? 1 : Math.min(1, 0.25 + (things / spot.things) ** 0.45);
		const reach = light.named ? Math.max(0.12, spot.r) : Math.max(0.1, spot.r * 1.1);
		near(spot.x, spot.z, reach * 1.6, (q, d2) => {
			const v = Math.exp((-2.2 * d2) / (reach * reach)) * bright;
			field[q * 4] += time * v;
			sum[q] += v;
			field[q * 4 + 1] = Math.min(1, field[q * 4 + 1] + v * 0.8);
		});
	}
	for (const { x, z, things } of light.away ?? [])
		for (let j = 0, n = share(things); j < n; j++) fly([x, z], ((j * 0.618) % 1) * 0.9, 1.5);
	for (let q = 0; q < sum.length; q++) field[q * 4] = sum[q] > 0.004 ? field[q * 4] / sum[q] : 9;
	near(self.x, self.z, self.r * 1.5, (q, d2) => {
		field[q * 4 + 2] = Math.max(field[q * 4 + 2], Math.exp((-2.4 * d2) / (self.r * self.r)));
	});

	const reached = ground.dots.map((dot) => {
		const c = dot.cell;
		if (!light.named && (place ? c.place === place : c === cell)) return 0;
		const to = arrives.get(c.at) ?? arrives.get(c.place.id);
		if (!to || to.left <= 0) return -1;
		to.left--;
		return to.time;
	});

	return {
		source,
		field,
		motes,
		ways: light.named ? [] : waysOf(ground, light, source, lit),
		dots: reached,
		lit
	};
}

/** Whether all that links two places says only what is installed by or after what, which a dotted way tells. */
const installs = (ties: LandFile['ties'], a: string, b: string): boolean =>
	ties.some(
		([one, other, , , only]) =>
			only === 'install' &&
			((one === placeOf(a) && other === placeOf(b)) || (one === placeOf(b) && other === placeOf(a)))
	);

function waysOf(
	ground: Ground,
	light: Light,
	source: [number, number],
	lit: Map<string, number>
): Way[] {
	const peak = (at: string): [number, number] | null => {
		const p = ground.by.get(at);
		if (p) return [p.peak.x, p.peak.z];
		const s = spotOf(ground, at);
		return s && [s.x, s.z];
	};
	const asked: [[number, number] | null, string, number, boolean][] = light.ways
		? light.ways.map(([from, to, n]) => [peak(from), to, n, from !== light.from])
		: [...lit]
				.sort((a, b) => b[1] - a[1])
				.slice(0, WAYS)
				.map(([to, n]) => [source, to, n, false]);
	return asked.flatMap(([from, at, things, later], i) => {
		const to = peak(at);
		if (!from || !to) return [];
		const d = Math.hypot(to[0] - from[0], to[1] - from[1]);
		if (d < 0.05) return [];
		const tens = Math.min(4, Math.floor(Math.log10(Math.max(1, things))));
		return {
			from,
			to,
			width: 1 + 0.35 * tens,
			bend: i % 2 ? -0.1 : 0.1,
			dotted: installs(ground.file.ties, light.from, at),
			start: d * 0.35 + (later ? 0.9 : 0)
		};
	});
}

function spotOf(ground: Ground, at: string): Spot | null {
	const c: Cell | undefined = ground.at.get(at);
	if (c) return { x: c.x, z: c.z, r: c.r, things: c.part.count.things };
	const p: Lying | undefined = ground.by.get(at);
	return p ? { x: p.x, z: p.z, r: p.r * 0.7, things: p.place.count.things } : null;
}
