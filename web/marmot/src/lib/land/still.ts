import { GLOW, type Way } from './glow.ts';
import { smoothstep } from './ground.ts';
import type { Colour, Painter, Scenery, Shape, Window } from './painter.ts';

const css = (c: Colour, alpha = 1) =>
	`rgb(${c.map((v) => Math.round(v * 255)).join(' ')} / ${alpha})`;
const mix = (a: number, b: number, t: number) => a + (b - a) * t;
const clamp = (v: number) => Math.max(0, Math.min(1, v));

/** The longest the page waits for a piece of the painting, in milliseconds. */
const PIECE = 12;
/** How much of what isn't lit goes to paper while something is. */
const HUSH = 0.62;

/** The land without a graphics card: seen from above and painted by the processor, in pieces so that the page goes on. The ground is painted only when it changed. Light, ways and dots are laid over it. */
export function stillPainter(canvas: HTMLCanvasElement): Painter {
	const c = canvas.getContext('2d') as CanvasRenderingContext2D;
	const ground = document.createElement('canvas');
	const veil = document.createElement('canvas');
	veil.width = GLOW.columns;
	veil.height = GLOW.rows;
	let field: Float32Array | null = null;
	let ways: Way[] = [];
	let reached: { shape: Shape; times: number[] } | null = null;
	let changes = 0;
	let laid = '';
	let painted = '';
	let last: Shape | null = null;
	let ended = false;
	let waiting: ReturnType<typeof setTimeout> | undefined;

	const nothing = () => {};
	return {
		still: true,
		prepare: nothing,
		share: nothing,
		free: nothing,
		load: (g) => ({ ground: g }),
		reach(shape, times) {
			reached = times && { shape, times };
			changes++;
		},
		light(f, _motes, w) {
			field = f;
			ways = w;
			changes++;
		},
		dark() {
			field = null;
			ways = [];
			changes++;
		},
		end() {
			ended = true;
			clearTimeout(waiting);
		},
		draw(s) {
			const shape = s.mix < 0.5 ? s.from : s.to;
			const window = s.mix < 0.5 ? s.fromWindow : s.toWindow;
			const place = placing(s, window);
			const under = [canvas.width, canvas.height, s.dark, ...s.gain.map((v) => +v.toFixed(1))]
				.concat(window, [...s.camera.slice(0, 2)])
				.join();
			if (last !== shape || painted !== under) {
				last = shape;
				painted = under;
				laid = '';
				paint(s, shape, place, () => lay(s, shape, place));
				return;
			}
			const over = `${changes} ${s.hush > 0.5}`;
			if (laid === '' || laid === over) return;
			lay(s, shape, place);
		}
	};

	/** From above the ground lies square to the frame, so that four numbers and a shift say where a spot is. */
	function placing(s: Scenery, window: Window) {
		const m = s.camera;
		const to = (x: number, z: number): [number, number] => {
			const u = (x - window[0]) / window[2];
			const v = (z - window[1]) / window[3];
			const d = m[3] * u + m[11] * v + m[15];
			return [
				((m[0] * u + m[8] * v + m[12]) / d / 2 + 0.5) * canvas.width,
				(0.5 - (m[1] * u + m[9] * v + m[13]) / d / 2) * canvas.height
			];
		};
		const o = to(0, 0);
		const x = to(0.1, 0);
		const z = to(0, 0.1);
		return {
			to,
			o,
			a: (x[0] - o[0]) * 10,
			b: (z[0] - o[0]) * 10,
			d: (x[1] - o[1]) * 10,
			e: (z[1] - o[1]) * 10
		};
	}
	type Placing = ReturnType<typeof placing>;

	function paint(s: Scenery, shape: Shape, { o, a, b, d, e }: Placing, done: () => void) {
		clearTimeout(waiting);
		const g = shape.ground;
		const { columns, rows } = g;
		const [w, h] = [canvas.width, canvas.height];
		const { ink, dark, scale: px } = s;
		const gain = [...s.gain];
		const det = a * e - b * d;
		const perPixel = 1 / Math.abs(a);

		const read = (from: Float32Array, u: number, v: number, channel: number) => {
			const x = u | 0;
			const y = v | 0;
			const [f, k] = [u - x, v - y];
			const q = (y * columns + x) * 4 + channel;
			const r = q + columns * 4;
			return (
				(from[q] * (1 - f) + from[q + 4] * f) * (1 - k) + (from[r] * (1 - f) + from[r + 4] * f) * k
			);
		};

		const image = c.createImageData(w, h);
		const out = image.data;
		let j = 0;
		const piece = () => {
			if (ended) return;
			const end = performance.now() + PIECE;
			while (j < h && performance.now() < end) row(j++);
			if (j < h) {
				waiting = setTimeout(piece);
				return;
			}
			ground.width = w;
			ground.height = h;
			ground.getContext('2d')?.putImageData(image, 0, 0);
			done();
		};
		piece();

		function row(j: number) {
			for (let i = 0, q = j * w * 4; i < w; i++, q += 4) {
				const x = (e * (i - o[0]) - b * (j - o[1])) / det;
				const z = (a * (j - o[1]) - d * (i - o[0])) / det;
				const u = ((x + g.half.x) / (2 * g.half.x)) * (columns - 1);
				const v = ((z + g.half.z) / (2 * g.half.z)) * (rows - 1);
				if (u < 0 || v < 0 || u >= columns - 1 || v >= rows - 1) continue;
				const cover = read(g.shape, u, v, 3);
				if (cover < 0.02) continue;

				const height = read(g.shape, u, v, 0);
				const sx = read(g.shape, u, v, 1);
				const sz = read(g.shape, u, v, 2);
				const fog = read(g.marks, u, v, 0) * gain[2];
				const red = read(g.marks, u, v, 1) * gain[0];
				const gold = read(g.marks, u, v, 2) * gain[1];
				const furrow = read(g.marks, u, v, 3);
				const [nx, nz] = [-sx * 0.85, -sz * 1.16];
				const sun = Math.max(0, (nx * -0.843 + 0.535 + nz * 0.123) / Math.hypot(nx, 1, nz));
				const up = clamp((sun - 0.535) * 2.6);
				const down = clamp((0.535 - sun) * 2.1);
				const clear = 1 - 0.93 * smoothstep(0.05, 0.7, fog);
				const slope = Math.hypot(sx, sz) * perPixel;
				const line = (n: number, wide: number) => {
					const f = height * n;
					const across = Math.max(1e-4, slope * n);
					const on = Math.max(0, 1 - Math.abs(f - Math.round(f)) / (across * wide));
					return on * clamp(1.4 - across * 2);
				};
				const ring = height > 0.02 ? line(24, px * 0.9) * 0.45 : 0;
				const step = height > 0.12 ? line(6, px * 1.1) * 0.5 : 0;
				const low =
					height > 0.009 ? line(66, px * 0.8) * 0.45 * (1 - smoothstep(0.09, 0.17, height)) : 0;
				const edge =
					Math.abs(read(g.shape, Math.min(columns - 2, u + 0.2), v, 3) - cover) +
					Math.abs(read(g.shape, u, Math.min(rows - 2, v + 0.2), 3) - cover);
				const rim = Math.max(0, 1 - Math.abs(cover - 0.42) / (Math.max(0.006, edge) * 1.4)) * 0.4;
				const chance = (Math.imul((i * 73856093) ^ (j * 19349663), 1540483477) >>> 0) / 4294967296;
				const thick = Math.max(
					(dark ? 0.02 + 0.14 * up : 0.008 + 0.075 * down) * clear,
					0.07 * smoothstep(0.3, 0.8, fog)
				);
				const grain = chance < thick * smoothstep(0.2, 0.42, cover);

				for (let k = 0; k < 3; k++) {
					let p = mix(ink.paper[k], ink.soil[k], smoothstep(0.1, 0.6, cover));
					p = mix(p, ink.shade[k], down * (dark ? 0.75 : 0.26) * clear);
					p = mix(p, ink.lit[k], up * (dark ? 0.36 : 0.9) * clear);
					p = mix(p, ink.ring[k], Math.max(ring, low) * clear);
					p = mix(p, ink.step[k], Math.max(step * clear, rim));
					const gap = dark ? ink.paper[k] : mix(ink.paper[k], ink.ring[k], 0.12);
					p = mix(p, gap, smoothstep(0.25, 0.95, furrow) * 0.8);
					p = mix(p, ink.mist[k], Math.min(1, fog) * (dark ? 0.2 : 0.86));
					p = mix(p, ink.gold[k], Math.min(1, gold) * 0.45 * (1 - Math.min(1, fog)));
					p = mix(p, ink.heat[k], Math.min(0.8, red * (dark ? 0.65 : 0.5)));
					if (grain)
						p = mix(p, fog <= 0.4 && dark ? ink.lit[k] : ink.ink[k], fog > 0.4 ? 0.3 : 0.5);
					out[q + k] = p * 255;
				}
				out[q + 3] = smoothstep(0.015, 0.42, cover) * 255;
			}
		}
	}

	/** Puts the ground down with the light, the ways and the dots over it. */
	function lay(s: Scenery, shape: Shape, place: Placing) {
		laid = `${changes} ${s.hush > 0.5}`;
		const hushed = s.hush > 0.5;
		const { ink, scale: px } = s;
		const { to } = place;
		c.clearRect(0, 0, canvas.width, canvas.height);
		c.drawImage(ground, 0, 0);
		if (field) {
			// Only where there is land
			c.globalCompositeOperation = 'source-atop';
			if (hushed)
				spread(shape, place, ink.paper, (glow, self) => HUSH * (1 - clamp((glow + self) * 1.4)));
			spread(shape, place, ink.go, (glow, self) => Math.min(0.5, glow * 0.36 + self * 0.3));
			c.globalCompositeOperation = 'source-over';
		}

		c.lineCap = 'round';
		for (const way of ways) {
			const across = [-(way.to[1] - way.from[1]) * way.bend, (way.to[0] - way.from[0]) * way.bend];
			c.beginPath();
			for (let i = 0; i <= 30; i++) {
				const t = i / 30;
				const out = Math.sin(t * Math.PI);
				c.lineTo(
					...to(
						mix(way.from[0], way.to[0], t) + across[0] * out,
						mix(way.from[1], way.to[1], t) + across[1] * out
					)
				);
			}
			c.setLineDash(way.dotted ? [2 * px, 5 * px] : []);
			c.lineWidth = way.width * px;
			c.strokeStyle = css(ink.go, 0.85);
			c.stroke();
		}
		c.setLineDash([]);
		const rest = hushed ? 1 - HUSH : 1;
		shape.ground.dots.forEach((dot, i) => {
			const on = reached?.shape === shape && reached.times[i] >= 0;
			c.beginPath();
			c.arc(...to(dot.x, dot.z), px * (dot.heat ? 3 : on ? 2.8 : dot.size / 2), 0, 7);
			if (on) c.fillStyle = css(ink.go);
			else if (dot.heat) c.fillStyle = css(ink.bad, 0.8 * rest);
			else if (dot.fresh) c.fillStyle = css(ink.gold);
			else c.fillStyle = css(ink.ink, (dot.known ? 0.7 : 0.3) * rest);
			c.fill();
		});
	}

	/** Spreads one colour over the ground, as thick as `alpha` says for the light there. */
	function spread(
		{ ground: g }: Shape,
		{ o, a, b, d, e }: Placing,
		colour: Colour,
		alpha: (glow: number, self: number) => number
	) {
		const { columns, rows } = GLOW;
		const v = veil.getContext('2d') as CanvasRenderingContext2D;
		const image = v.createImageData(columns, rows);
		const f = field as Float32Array;
		for (let q = 0; q < columns * rows * 4; q += 4) {
			for (let k = 0; k < 3; k++) image.data[q + k] = colour[k] * 255;
			image.data[q + 3] = alpha(f[q + 1] || 0, f[q + 2] || 0) * 255;
		}
		v.putImageData(image, 0, 0);
		const sx = (2 * g.half.x) / (columns - 1);
		const sz = (2 * g.half.z) / (rows - 1);
		c.setTransform(
			a * sx,
			d * sx,
			b * sz,
			e * sz,
			o[0] - a * g.half.x - b * g.half.z - (a * sx + b * sz) / 2,
			o[1] - d * g.half.x - e * g.half.z - (d * sx + e * sz) / 2
		);
		c.drawImage(veil, 0, 0);
		c.resetTransform();
	}
}
