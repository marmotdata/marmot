import type { Ground } from './ground.ts';
import { smoothstep } from './ground.ts';

/** How high a height of 1 stands on ground 2.84 wide. */
export const RISE = 0.78;
/** The ground is drawn wider than it is deep, as a landscape is seen. */
const WIDE = 1.5;
const FIELD = 1 / Math.tan(0.226);
const FROM_ABOVE = 1.55;

/** Scale and shift that fit one level into the frame, and how steeply it is looked at. */
export type Fit = [scale: number, x: number, y: number, scaleX: number, tilt: number];

export interface Frame {
	width: number;
	height: number;
	half: { x: number; z: number };
	/** A phone's upright frame. */
	tall: boolean;
	fromAbove: boolean;
}

/** A camera that looks at (0, y, z) from `distance` away, columns first. */
function lookAt(
	f: Frame,
	distance: number,
	tilt: number,
	turn: number,
	y: number,
	z: number,
	wide: number
): Float32Array {
	const near = 0.1;
	const far = 30;
	const [cy, sy, ct, st] = [Math.cos(turn), Math.sin(turn), Math.cos(tilt), Math.sin(tilt)];
	const view = [cy, -sy * st, sy * ct, 0, 0, ct, st, 0, -sy, -cy * st, cy * ct, 0];
	const eye = [
		-(view[4] * y + view[8] * z),
		-(view[5] * y + view[9] * z),
		-(view[6] * y + view[10] * z) - distance
	];
	const scale = [(FIELD * f.height) / f.width, FIELD];
	const depth = (far + near) / (near - far);
	const m = new Float32Array(16);
	for (let c = 0; c < 3; c++) {
		m[c * 4] = view[c * 4] * scale[0];
		m[c * 4 + 1] = view[c * 4 + 1] * scale[1];
		m[c * 4 + 2] = view[c * 4 + 2] * depth;
		m[c * 4 + 3] = -view[c * 4 + 2];
	}
	for (let i = 0; i < 4; i++) m[i] *= wide;
	m[12] = eye[0] * scale[0];
	m[13] = eye[1] * scale[1];
	m[14] = eye[2] * depth + (2 * far * near) / (near - far);
	m[15] = -eye[2];
	return m;
}

function bare(f: Frame, tilt: number, turn = 0, nod = 0): Float32Array {
	const wide = f.tall ? 1 : WIDE;
	if (f.fromAbove) return lookAt(f, 14, tilt + nod * 0.3, turn * 0.3, 0, 0, wide);
	const distance = Math.max((f.half.x * wide * f.height) / (0.23 * f.width), f.tall ? 0 : 3.35);
	if (f.tall) return lookAt(f, distance + 0.2, tilt + nod, turn, 0.05, 0.02, wide);
	return lookAt(f, distance, tilt + nod, turn, 0.2, 0, wide);
}

/** Where a point lands, from -1 to 1 both ways with up positive. */
export function project(m: Float32Array, x: number, y: number, z: number): [number, number] {
	const w = m[3] * x + m[7] * y + m[11] * z + m[15];
	return [
		(m[0] * x + m[4] * y + m[8] * z + m[12]) / w,
		(m[1] * x + m[5] * y + m[9] * z + m[13]) / w
	];
}

/** Low land is looked at from higher up, where there is more of it to see. */
export function tiltFor(ground: Ground, f: Frame): number {
	if (f.fromAbove) return FROM_ABOVE;
	const top = Math.max(0, ...ground.places.map((p) => p.peak.y));
	return (f.tall ? 0.86 : 0.8) + 0.26 * (1 - smoothstep(0.17, 0.6, top));
}

/** The box a level takes up in the frame before it is fitted. */
function reach(ground: Ground, f: Frame, tilt: number): [number, number, number, number] {
	const m = bare(f, tilt);
	let [x0, x1, y0, y1] = [9, -9, 9, -9];
	const put = (x: number, y: number, z: number) => {
		const [u, v] = project(m, x, y, z);
		x0 = Math.min(x0, u);
		x1 = Math.max(x1, u);
		y0 = Math.min(y0, v);
		y1 = Math.max(y1, v);
	};
	for (const p of ground.places) {
		put(p.peak.x, p.peak.y * RISE + 0.03, p.peak.z);
		for (let t = 0; t < 6.2; t += 0.52)
			put(p.x + Math.cos(t) * p.r * 1.05, 0.02, p.z + Math.sin(t) * p.r * 1.05);
	}
	return [x0, x1, y0, y1];
}

/** Fills the frame with a level, with room for the names above it. */
export function fit(ground: Ground, f: Frame): Fit {
	const tilt = tiltFor(ground, f);
	const [x0, x1, y0, y1] = reach(ground, f, tilt);
	const wide = 2 - 48 / f.width;
	const top = (f.fromAbove ? 72 : 104) / f.height;
	const high = 2 - top - 20 / f.height;
	const most = f.fromAbove ? 9 : ground.places.length < 12 ? 1.12 : 1.4;
	const scale = Math.min(wide / (x1 - x0), high / (y1 - y0), most);
	const scaleX = Math.min(wide / (x1 - x0), scale * 1.35);
	return [
		scale,
		(-(x0 + x1) / 2) * scaleX,
		(-(y0 + y1) / 2) * scale - top / 2 + 10 / f.height,
		scaleX,
		tilt
	];
}

/** Whether a level still fits the frame as another was fitted into it, so that a change needn't move the view. */
export function stillFits(ground: Ground, f: Frame, [scale, x, y, scaleX, tilt]: Fit): boolean {
	const [x0, x1, y0, y1] = reach(ground, f, tilt);
	return (
		x0 * scaleX + x > -1 &&
		x1 * scaleX + x < 1 &&
		y0 * scale + y > -1.02 &&
		y1 * scale + y < 1 - 60 / f.height
	);
}

/** The camera for a fit, turned a little by where the pointer is. */
export function camera(f: Frame, [scale, x, y, scaleX, tilt]: Fit, turn: number, nod: number) {
	const m = bare(f, tilt, turn, nod);
	for (let c = 0; c < 4; c++) {
		m[c * 4] = m[c * 4] * scaleX + x * m[c * 4 + 3];
		m[c * 4 + 1] = m[c * 4 + 1] * scale + y * m[c * 4 + 3];
	}
	return m;
}
