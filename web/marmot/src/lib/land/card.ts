import { RISE } from './camera.ts';
import { GLOW } from './glow.ts';
import type { Painter, Scenery, Shape } from './painter.ts';
import { pause, type Pieces } from './pieces.ts';
import { SHADERS, type ShaderName } from './shaders.ts';

/** Floats of one dot, one patch of mist, one mote and one corner of a way. */
const DOT = 8;
const PATCH = 4;
const MOTE = 8;
const CORNER = 12;
/** How many motes follow each other as one tail, and into how many pieces a way is cut. */
const TAIL = 5;
const PIECES = 40;
const TEXTURES = ['A0', 'A1', 'B0', 'B1', 'W'];

interface CardShape extends Shape {
	heights: WebGLTexture;
	marks: WebGLTexture;
	dots: Float32Array;
	sizes: number[];
	dotBuffer: WebGLBuffer;
	dotArray: WebGLVertexArrayObject;
	mist: Float32Array;
	mistBuffer: WebGLBuffer;
	mistArray: WebGLVertexArrayObject;
}

interface Drawn {
	array: WebGLVertexArrayObject;
	buffers: WebGLBuffer[];
	count: number;
}

interface Program {
	program: WebGLProgram;
	uniforms: Record<string, WebGLUniformLocation>;
}

/** A processor can pretend to be a graphics card, but is too slow at it. */
const PRETENDS = /swiftshader|llvmpipe|softpipe|software|basic render/i;

/** Draws the land with the graphics card, or null where there is none. */
export async function cardPainter(canvas: HTMLCanvasElement): Promise<Painter | null> {
	const context = canvas.getContext('webgl2', {
		antialias: (devicePixelRatio || 1) < 1.5,
		alpha: true,
		premultipliedAlpha: true,
		powerPreference: 'low-power',
		failIfMajorPerformanceCaveat: true
	});
	if (!context) return null;
	const gl = context;
	await pause();
	const info = gl.getExtension('WEBGL_debug_renderer_info');
	const name = String(gl.getParameter(info ? info.UNMASKED_RENDERER_WEBGL : gl.RENDERER));
	const programs = PRETENDS.test(name) ? null : await compile(gl);
	if (!programs) {
		gl.getExtension('WEBGL_lose_context')?.loseContext();
		return null;
	}

	const buffer = (data: AllowSharedBufferSource, old?: WebGLBuffer) => {
		const b = old ?? gl.createBuffer();
		gl.bindBuffer(gl.ARRAY_BUFFER, b);
		gl.bufferData(gl.ARRAY_BUFFER, data, gl.STATIC_DRAW);
		return b;
	};
	/** An array of points read as `parts` vectors of `size` floats each. */
	const array = (b: WebGLBuffer, parts: number, size = 4) => {
		const v = gl.createVertexArray();
		gl.bindVertexArray(v);
		gl.bindBuffer(gl.ARRAY_BUFFER, b);
		for (let i = 0; i < parts; i++) {
			gl.enableVertexAttribArray(i);
			gl.vertexAttribPointer(i, size, gl.FLOAT, false, parts * size * 4, i * size * 4);
		}
		gl.bindVertexArray(null);
		return v;
	};
	const texture = (data: Float32Array, w: number, h: number, old?: WebGLTexture) => {
		const t = old ?? gl.createTexture();
		gl.bindTexture(gl.TEXTURE_2D, t);
		gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA16F, w, h, 0, gl.RGBA, gl.FLOAT, data);
		gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
		gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
		gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
		gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
		return t;
	};
	const drop = (d: Drawn | null) => {
		if (!d) return;
		d.buffers.forEach((b) => gl.deleteBuffer(b));
		gl.deleteVertexArray(d.array);
	};

	const dark = () => {
		drop(motes);
		drop(ways);
		motes = ways = null;
	};
	const blank = texture(new Float32Array(4), 1, 1);
	let glow: WebGLTexture | null = null;
	let mesh: Drawn | null = null;
	let grains: Drawn | null = null;
	let motes: Drawn | null = null;
	let ways: Drawn | null = null;

	return {
		still: false,
		*prepare(half, plain) {
			const m = meshOf(half, plain);
			yield;
			const g = yield* grainsOf(half, plain);
			drop(mesh);
			drop(grains);
			mesh = m;
			grains = g;
		},
		load(ground): CardShape {
			const dots = new Float32Array(ground.dots.length * DOT);
			ground.dots.forEach((d, i) =>
				dots.set([d.x, d.z, d.size, -1, +d.known, +d.fresh, d.heat, 0], i * DOT)
			);
			const mist = new Float32Array(ground.mist.flat());
			const dotBuffer = buffer(dots);
			const mistBuffer = buffer(mist);
			return {
				ground,
				heights: texture(ground.shape, ground.columns, ground.rows),
				marks: texture(ground.marks, ground.columns, ground.rows),
				dots,
				sizes: ground.dots.map((d) => d.size),
				dotBuffer,
				dotArray: array(dotBuffer, 2),
				mist,
				mistBuffer,
				mistArray: array(mistBuffer, 1)
			};
		},
		share(from, to) {
			const a = from as CardShape;
			const b = to as CardShape;
			pair(a.dots, b.dots, DOT, [0, 1, 2, 4, 5, 6], (i, j) => {
				a.dots[i + 7] = -1;
				b.dots[j + 7] = 1;
			});
			pair(a.mist, b.mist, PATCH, [0, 1, 2, 3], (i, j) => {
				a.mist[i + 2] = 0;
				b.mist[j + 2] *= -1;
			});
			for (const s of [a, b]) {
				buffer(s.dots, s.dotBuffer);
				buffer(s.mist, s.mistBuffer);
			}
		},
		free(shape) {
			const s = shape as CardShape;
			gl.deleteTexture(s.heights);
			gl.deleteTexture(s.marks);
			gl.deleteBuffer(s.dotBuffer);
			gl.deleteBuffer(s.mistBuffer);
			gl.deleteVertexArray(s.dotArray);
			gl.deleteVertexArray(s.mistArray);
		},
		reach(shape, times, grow) {
			const s = shape as CardShape;
			s.sizes.forEach((size, i) => {
				const time = times ? times[i] : -1;
				s.dots[i * DOT + 3] = time;
				s.dots[i * DOT + 2] = size * (time >= 0 ? grow : 1);
			});
			buffer(s.dots, s.dotBuffer);
		},
		light(field, flying, lines) {
			dark();
			glow = texture(field, GLOW.columns, GLOW.rows, glow ?? undefined);
			if (flying.length) {
				const f = flying.flatMap((one) =>
					Array.from({ length: TAIL }, (_, i) => [
						...one.from,
						...one.to,
						one.start,
						one.lasts,
						i,
						0
					]).flat()
				);
				const b = buffer(new Float32Array(f));
				motes = { array: array(b, 2), buffers: [b], count: f.length / MOTE };
			}
			if (lines.length) {
				const f = lines.flatMap((way) => {
					const corner = (i: number, side: number) => [
						...way.from,
						...way.to,
						i / PIECES,
						side,
						0,
						way.width,
						way.bend,
						+way.dotted,
						way.start,
						0
					];
					return Array.from({ length: PIECES }, (_, i) => [
						...corner(i, -1),
						...corner(i + 1, -1),
						...corner(i, 1),
						...corner(i + 1, -1),
						...corner(i + 1, 1),
						...corner(i, 1)
					]).flat();
				});
				const b = buffer(new Float32Array(f));
				ways = { array: array(b, 3), buffers: [b], count: f.length / CORNER };
			}
		},
		dark,
		draw,
		end() {
			gl.getExtension('WEBGL_lose_context')?.loseContext();
		}
	};

	function draw(s: Scenery) {
		if (!mesh || !grains) return;
		const from = s.from as CardShape;
		const to = s.to as CardShape;
		gl.viewport(0, 0, canvas.width, canvas.height);
		gl.clearColor(0, 0, 0, 0);
		gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
		gl.enable(gl.DEPTH_TEST);
		gl.enable(gl.BLEND);
		gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA);
		[from.heights, from.marks, to.heights, to.marks, glow ?? blank].forEach((t, i) => {
			gl.activeTexture(gl.TEXTURE0 + i);
			gl.bindTexture(gl.TEXTURE_2D, t);
		});

		use('land', s);
		gl.enable(gl.POLYGON_OFFSET_FILL);
		gl.polygonOffset(1.5, 2);
		gl.bindVertexArray(mesh.array);
		gl.drawElements(gl.TRIANGLES, mesh.count, gl.UNSIGNED_INT, 0);
		gl.disable(gl.POLYGON_OFFSET_FILL);
		gl.depthMask(false);

		use('grain', s);
		points(grains.array, grains.count);
		for (const name of ['mist', 'spot'] as const) {
			const u = use(name, s);
			for (const [which, shape] of [from, to].entries()) {
				if (which === 0 ? s.mix >= 1 : s.mix <= 0) continue;
				gl.uniform1f(u.which, which);
				if (name === 'mist') points(shape.mistArray, shape.mist.length / PATCH);
				else points(shape.dotArray, shape.dots.length / DOT);
			}
		}
		if (ways && s.lit >= 0) {
			// A way shows whole, fainter where a hill stands before it
			const u = use('way', s);
			gl.bindVertexArray(ways.array);
			gl.disable(gl.DEPTH_TEST);
			gl.uniform1f(u.through, 0.3);
			gl.drawArrays(gl.TRIANGLES, 0, ways.count);
			gl.enable(gl.DEPTH_TEST);
			gl.uniform1f(u.through, 0.75);
			gl.drawArrays(gl.TRIANGLES, 0, ways.count);
		}
		if (motes && s.lit >= 0) {
			use('mote', s);
			points(motes.array, motes.count);
		}
		gl.depthMask(true);
		gl.bindVertexArray(null);
	}

	function points(v: WebGLVertexArrayObject, count: number) {
		if (!count) return;
		gl.bindVertexArray(v);
		gl.drawArrays(gl.POINTS, 0, count);
	}

	function use(name: ShaderName, s: Scenery) {
		const { program, uniforms: u } = programs![name];
		gl.useProgram(program);
		TEXTURES.forEach((t, i) => u[t] && gl.uniform1i(u[t], i));
		const one = {
			hush: s.hush,
			ext: s.reach,
			mx: s.mix,
			risen: s.risen,
			time: s.drift,
			tw: s.lit,
			st: s.stirred,
			dpr: s.scale,
			HY: RISE,
			dark: +s.dark
		};
		for (const [k, v] of Object.entries(one)) if (u[k]) gl.uniform1f(u[k], v);
		const { ink } = s;
		const three = { ...ink, ring5: ink.step, gain: s.gain };
		for (const [k, v] of Object.entries(three)) if (u[k]) gl.uniform3fv(u[k], v);
		if (u.P) gl.uniformMatrix4fv(u.P, false, s.camera);
		if (u.mA) gl.uniform4fv(u.mA, s.fromWindow);
		if (u.mB) gl.uniform4fv(u.mB, s.toWindow);
		if (u.box) gl.uniform4f(u.box, s.half.x, s.half.z, s.half.x, s.half.z);
		if (u['stir[0]']) gl.uniform4fv(u['stir[0]'], s.stirs);
		if (u.src) gl.uniform2fv(u.src, s.source);
		if (u.px) gl.uniform2f(u.px, canvas.width / 2, canvas.height / 2);
		return u;
	}

	function meshOf(half: { x: number; z: number }, plain: boolean): Drawn {
		const [columns, rows] = plain ? [130, 80] : [230, 130];
		const at = new Float32Array((columns + 1) * (rows + 1) * 2);
		let k = 0;
		for (let j = 0; j <= rows; j++)
			for (let i = 0; i <= columns; i++) {
				at[k++] = ((i / columns) * 2 - 1) * half.x;
				at[k++] = ((j / rows) * 2 - 1) * half.z;
			}
		const corners = new Uint32Array(columns * rows * 6);
		k = 0;
		for (let j = 0; j < rows; j++)
			for (let i = 0; i < columns; i++) {
				const a = j * (columns + 1) + i;
				const b = a + columns + 1;
				corners.set([a, a + 1, b, a + 1, b + 1, b], k);
				k += 6;
			}
		const points = buffer(at);
		const v = array(points, 1, 2);
		const index = gl.createBuffer();
		gl.bindVertexArray(v);
		gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, index);
		gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, corners, gl.STATIC_DRAW);
		gl.bindVertexArray(null);
		return { array: v, buffers: [points, index], count: corners.length };
	}

	function* grainsOf(half: { x: number; z: number }, plain: boolean): Pieces<Drawn> {
		const step = Math.sqrt((half.x * half.z * 4) / (plain ? 40000 : 150000));
		const across = Math.ceil((2 * half.x) / step);
		const down = Math.ceil((2 * half.z) / (step * 0.87));
		const at = new Float32Array(across * down * 2);
		// Seeded, so that the same land has the same grains
		let seed = 7;
		const chance = () => (seed = (seed * 16807) % 2147483647) / 2147483647 - 0.5;
		for (let j = 0, k = 0; j < down; j++) {
			for (let i = 0; i < across; i++) {
				at[k++] = (i + (j & 1) / 2 + chance() * 0.85) * step - half.x;
				at[k++] = (j * 0.87 + chance() * 0.85) * step - half.z;
			}
			if (j % 16 === 0) yield;
		}
		const b = buffer(at);
		return { array: array(b, 1, 2), buffers: [b], count: at.length / 2 };
	}
}

/** Finds what two lists of points have in common by the floats named in `by`. */
function pair(
	a: Float32Array,
	b: Float32Array,
	size: number,
	by: number[],
	found: (i: number, j: number) => void
) {
	const key = (list: Float32Array, i: number) =>
		by.map((k) => Math.abs(list[i + k]).toFixed(3)).join();
	const at = new Map<string, number>();
	for (let i = 0; i < a.length; i += size) at.set(key(a, i), i);
	for (let j = 0; j < b.length; j += size) {
		const i = at.get(key(b, j));
		if (i !== undefined) found(i, j);
	}
}

/** How often it asks whether the driver is done, in milliseconds. */
const ASK = 20;

async function compile(gl: WebGL2RenderingContext): Promise<Record<ShaderName, Program> | null> {
	const names = Object.keys(SHADERS) as ShaderName[];
	// All are started before any is asked about, so that the driver can work on them side by side
	const programs = names.map((name) => {
		const program = gl.createProgram();
		SHADERS[name].forEach((source, i) => {
			const shader = gl.createShader(i ? gl.FRAGMENT_SHADER : gl.VERTEX_SHADER) as WebGLShader;
			gl.shaderSource(shader, source);
			gl.compileShader(shader);
			gl.attachShader(program, shader);
		});
		['p', 'q', 'r'].forEach((attribute, i) =>
			gl.bindAttribLocation(program, i, name === 'grain' && i === 0 ? 'p0' : attribute)
		);
		gl.linkProgram(program);
		return program;
	});
	const done = gl.getExtension('KHR_parallel_shader_compile')?.COMPLETION_STATUS_KHR;
	const out = {} as Record<ShaderName, Program>;
	for (const [i, program] of programs.entries()) {
		await pause();
		while (done && !gl.isContextLost() && !gl.getProgramParameter(program, done))
			await new Promise((resolve) => setTimeout(resolve, ASK));
		if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
			if (!gl.isContextLost()) console.error('land:', names[i], gl.getProgramInfoLog(program));
			return null;
		}
		const uniforms: Record<string, WebGLUniformLocation> = {};
		const count = gl.getProgramParameter(program, gl.ACTIVE_UNIFORMS) as number;
		for (let u = 0; u < count; u++) {
			const { name } = gl.getActiveUniform(program, u) as WebGLActiveInfo;
			uniforms[name] = gl.getUniformLocation(program, name) as WebGLUniformLocation;
		}
		out[names[i]] = { program, uniforms };
	}
	return out;
}
