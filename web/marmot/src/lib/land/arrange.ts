import { HALF } from './ground.ts';
import type { Pieces } from './pieces.ts';

/** Where places lie when the server hasn't said: by their sizes and the links they share, with no chance in it, so that the same places always lie the same. */
export interface Laid {
	x: number;
	y: number;
	r: number;
}

const GOLDEN = 2.39996;
const TURNS = 120;
/** The least distance between two places, as a share of both their widths. Linked ones may touch. */
const APART = 0.76;
/** Width grows by this power of what a place holds, or one large place would leave no room for the rest. */
const POWER = 0.36;

/** Lays places of these sizes side by side. `near` says how much two of them belong together, from 0 to 1. */
export function* arranging(
	sizes: number[],
	near: (i: number, j: number) => number = () => 0,
	tall: number[] = sizes.map(() => 0)
): Pieces<Laid[]> {
	const n = sizes.length;
	if (n === 0) return [];
	const [W, D] = [HALF.x, HALF.z];
	const raw = sizes.map((s) => Math.max(1, s) ** POWER);
	const top = Math.max(...raw);
	if (n === 1) return [{ x: 0, y: 0, r: D * 0.62 }];
	const wide = raw.map((v) => Math.max(v, top * 0.3));
	const full = wide.reduce((sum, r) => sum + r * r * Math.PI, 0);
	const fill = (0.6 + 0.12 * Math.min(1, n / 12)) * Math.min(1, 0.25 + n / 9);
	const k = Math.min(Math.sqrt((W * D * 4 * fill) / full), (D * 0.74) / top);
	const r = wide.map((v) => v * k);

	const pairs: [i: number, j: number, near: number][] = [];
	for (let i = 0; i < n; i++) for (let j = i + 1; j < n; j++) pairs.push([i, j, near(i, j)]);

	// A handful fits well wherever it starts
	const tries = n > 12 ? 7 : 2;
	let best = { cost: Infinity, x: [] as number[], y: [] as number[] };
	for (let s = 0; s < tries; s++) {
		const at = r.map((_, i) => {
			const turn = i * GOLDEN + s * 0.391;
			const d = Math.sqrt((i + 0.4) / n) * 0.8;
			return { x: Math.cos(turn) * d * W, y: Math.sin(turn) * d * D };
		});
		for (let t = 0; t < TURNS; t++) {
			settle(at, t);
			if (t % 20 === 0) yield;
		}
		for (let t = 0; t < 30; t++) part(at);
		const cost = strain(at);
		// Turned about it costs the same but may hide less, as a high place hides what lies behind it
		for (const way of [1, -1]) {
			const c = cost + hidden(at, way);
			if (c < best.cost - 1e-9)
				best = { cost: c, x: at.map((p) => p.x), y: at.map((p) => p.y * way) };
		}
	}
	const middle = (a: number[]) =>
		(Math.min(...a.map((v, i) => v - r[i])) + Math.max(...a.map((v, i) => v + r[i]))) / 2;
	const [cx, cy] = [middle(best.x), middle(best.y)];
	return r.map((one, i) => ({ x: best.x[i] - cx, y: best.y[i] - cy, r: one }));

	function settle(at: { x: number; y: number }[], t: number) {
		const h = 0.22 * (1 - t / (TURNS * 1.1));
		for (const [i, j, f] of pairs) {
			const dx = at[j].x - at[i].x;
			const dy = at[j].y - at[i].y;
			const d = Math.hypot(dx, dy) || 1e-4;
			const want = (r[i] + r[j]) * (1.06 - 0.24 * Math.min(1, f * 1.6));
			let pull = d < want ? (d - want) * 0.9 : (d - want) * f * 0.7;
			if (t > TURNS * 0.78 && d >= want) pull *= 0.3;
			pull *= h / d;
			const share = r[j] / (r[i] + r[j]);
			at[i].x += dx * pull * share;
			at[i].y += dy * pull * share;
			at[j].x -= dx * pull * (1 - share);
			at[j].y -= dy * pull * (1 - share);
		}
		at.forEach((p, i) => {
			const mx = W * 0.93 - r[i];
			const my = D * 0.95 - r[i];
			p.x = Math.max(-mx, Math.min(mx, p.x * (1 - 0.012 * h * (D / W))));
			p.y = Math.max(-my, Math.min(my, p.y * (1 - 0.02 * h)));
		});
	}

	/** Moves places that still lie on each other apart, whatever they share. */
	function part(at: { x: number; y: number }[]) {
		for (const [i, j] of pairs) {
			const dx = at[j].x - at[i].x;
			const dy = at[j].y - at[i].y;
			const d = Math.hypot(dx, dy) || 1e-4;
			const short = ((r[i] + r[j]) * APART - d) / d / 2;
			if (short <= 0) continue;
			at[i].x -= dx * short;
			at[i].y -= dy * short;
			at[j].x += dx * short;
			at[j].y += dy * short;
		}
	}

	function strain(at: { x: number; y: number }[]): number {
		let sum = 0;
		for (const [i, j, f] of pairs) {
			const d = Math.hypot(at[i].x - at[j].x, at[i].y - at[j].y);
			sum += f * d + 10 * Math.max(0, (r[i] + r[j]) * 0.84 - d);
			// Nor may a low place lie on the slope of a high one, where it would look as high
			for (const [a, b] of [
				[i, j],
				[j, i]
			])
				sum += 5 * Math.max(0, tall[b] * Math.exp((-2.2 * d) / r[b]) - tall[a] * 0.6);
		}
		return sum * 0.55;
	}

	function hidden(at: { x: number; y: number }[], way: number): number {
		let sum = 0;
		for (const [i, j] of pairs)
			for (const [back, front] of [
				[i, j],
				[j, i]
			]) {
				const dy = (at[front].y - at[back].y) * way;
				if (dy <= 0) continue;
				const beside = Math.abs(at[back].x - at[front].x) / ((r[i] + r[j]) * 0.62);
				sum +=
					5 *
					Math.max(0, 1 - beside) *
					Math.max(0, tall[front] * 0.75 - dy * 0.9 + 0.12) *
					(0.35 + tall[back]);
			}
		return sum;
	}
}
