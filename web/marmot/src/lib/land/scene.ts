import {
	camera,
	fit,
	project,
	RISE,
	stillFits,
	type Fit,
	type Frame as ViewFrame
} from './camera.ts';
import { cardPainter } from './card.ts';
import { above, inside, placeOf, type LandFile } from './file.ts';
import { glowFrom, type Light } from './glow.ts';
import { HALF, shaping, smoothstep, type Ground, type Lying } from './ground.ts';
import { readInk } from './ink.ts';
import { STIRS, type Ink, type Painter, type Shape, type Window } from './painter.ts';
import { atOnce, inPieces, pause, type Pieces } from './pieces.ts';
import { stillPainter } from './still.ts';
import { putTags, type Box, type Slot, type Tag } from './tags.ts';

/** What the land tells the page it stands on. */
export interface SceneEvents {
	/** A level stands: its names can be written. */
	onground(ground: Ground): void;
	/** A place is pointed at, or none. */
	onpoint(id: string | null): void;
	/** These places are lit with how many things in each, and what lies outside this level. */
	onlit(lit: Lit | null): void;
}

export interface Lit {
	from: string;
	places: Map<string, number>;
	exits: { name: string; things: number; x: number; z: number }[];
}

export type Lens = 'wrong' | 'new' | 'mist' | null;

export interface SceneOptions {
	/** Gives the file of a level, or null where there is none. */
	source: (at: string) => Promise<LandFile | null>;
	/** The still, whatever the machine can do. */
	still?: boolean;
	/** What names keep clear of, such as the page's own header over the land. */
	taken?: () => Element[];
}

interface Look {
	from: Level;
	to: Level;
	fromWindow: Window;
	toWindow: Window;
	mix: number;
	reach: number;
}

interface Level {
	shape: Shape;
	ground: Ground;
	fit?: Fit;
	fitted?: string;
}

interface Move {
	start: number;
	lasts: number;
	step: (t: number) => void;
	done: () => void;
	end: Promise<void>;
}

const WHOLE: Window = [0, 0, 1, 1];
/** Milliseconds a light takes to reach everything, a change to settle and a flight to land. */
const LIGHT = 4600;
const CHANGE = 2000;
const FLIGHT = 950;
/** Milliseconds a place stirs, once each time it is told to. */
const STIR = 2800;
/** After this long without a hand on the land the mist comes to rest. */
const AWAKE = 900;
/** Frames slower than this many milliseconds, about thirty in a row, and the land is drawn plainer, then as a still. */
const SLOW = 30;
/** The addresses on the way to a level, the whole first and itself last. */
const wayTo = (at: string): string[] =>
	at
		.split('/')
		.filter(Boolean)
		.reduce((way, id) => [...way, inside(way[way.length - 1], id)], ['']);
const ease = (t: number) => smoothstep(0, 1, t);

/** The land in a frame. It moves only when somebody points, goes in or the file changes, and draws nothing in between. */
export class Scene {
	#stage: HTMLElement;
	#on: SceneEvents;
	#o: SceneOptions;
	#canvas = document.createElement('canvas');
	#painter: Painter | null = null;
	#calm = matchMedia('(prefers-reduced-motion: reduce)');
	#files = new Map<string, LandFile>();
	#levels = new Map<string, Level>();
	#stood = new Map<string, Slot>();
	#at = '';
	#look: Look | null = null;
	#move: Move | null = null;
	#changing = false;
	#trip = {};
	#over: string | null = null;
	#pinned = false;
	#wait = 0;
	#litAt: number | null = null;
	#exits: Lit['exits'] = [];
	#source: [number, number] = [9, 9];
	#hushed = 0;
	#stirs = new Float32Array(STIRS * 4);
	#stirAt: number | null = null;
	#quiet = false;
	#gain: [number, number, number] = [1, 1, 1];
	#wanted: [number, number, number] = [1, 1, 1];
	#risen: number;
	#drift = 0;
	#flow = 0;
	#turn = 0;
	#nod = 0;
	#aim: [number, number] = [0, 0];
	#ink: Ink | null = null;
	#dark = false;
	#frame: ViewFrame = { width: 0, height: 0, half: HALF, tall: false, fromAbove: false };
	#camera: Float32Array = new Float32Array(16);
	#scale = 1;
	#plain = false;
	#late = 0;
	#woken = 0;
	#before = 0;
	#request = 0;
	#gone = false;
	#outOfSight = false;
	#stop = new AbortController();
	#sizes = new ResizeObserver(() => this.#resize());
	#sight = new IntersectionObserver(([e]) => {
		this.#outOfSight = !e.isIntersecting;
		if (!this.#outOfSight) this.#wake();
	});
	/** How many frames were drawn. */
	frames = 0;

	constructor(stage: HTMLElement, on: SceneEvents, options: SceneOptions) {
		this.#stage = stage;
		this.#on = on;
		this.#o = options;
		this.#risen = 0.35;
		this.#place(this.#canvas);
		const signal = this.#stop.signal;
		document.addEventListener(
			'visibilitychange',
			() => (document.hidden ? this.#rest() : this.#wake()),
			{ signal }
		);
		this.#calm.addEventListener('change', () => this.#wake(), { signal });
	}

	/** The level it shows. */
	get at(): string {
		return this.#at;
	}

	/** Painted as a still, for want of a graphics card. */
	get still(): boolean {
		return !!this.#painter?.still;
	}

	/** Nothing moves by itself: somebody asked for that, or it is a still. */
	get #calmly(): boolean {
		return this.#calm.matches || this.still;
	}

	get #ground(): Ground | undefined {
		return this.#look?.to.ground;
	}

	/** Shows a level for the first time. False where it is not there. */
	async start(at: string): Promise<boolean> {
		if (!(await this.#need(at)) || this.#gone) return false;
		if (this.#painter) return this.travel(at);
		this.#at = at;
		// In pieces, so that a slow machine can answer in between
		await pause();
		const card = this.#o.still ? null : await cardPainter(this.#canvas);
		if (this.#gone) return false;
		if (!card) this.#place(this.#fresh());
		this.#painter = card ?? stillPainter(this.#canvas);
		if (this.still) this.#risen = 1;
		if (this.#measure()) {
			await inPieces(this.#painter.prepare(this.#frame.half, this.#frame.tall));
			await this.#ready(at);
			await pause();
			if (this.#gone) return false;
			const { ground } = this.#stand(this.#at);
			await pause();
			if (this.#gone) return false;
			// Turned over meanwhile, the new ground has been told already
			if (ground === this.#look?.to.ground) this.#on.onground(ground);
			await pause();
			this.#wake();
		}
		this.#sizes.observe(this.#stage);
		this.#sight.observe(this.#stage);
		return true;
	}

	/** The same level a while later. Only what changed moves, to where it is now. */
	async change(file: LandFile): Promise<void> {
		await this.#move?.end;
		if (this.#gone) return;
		const was = this.#look?.to;
		if (!was || file.at !== this.#at) {
			this.#files.clear();
			this.#files.set(file.at, file);
			return;
		}
		if (JSON.stringify(file) === JSON.stringify(was.ground.file)) return;
		const { tall } = this.#frame;
		const now = await inPieces(this.#shape(file));
		// Somebody went elsewhere or turned the page over meanwhile: the next file will do
		if (this.#gone || this.#look?.to !== was || this.#at !== file.at || this.#frame.tall !== tall) {
			this.#painter?.free(now.shape);
			return;
		}
		this.light(null);
		for (const [at, level] of this.#levels) if (at !== file.at) this.#painter?.free(level.shape);
		this.#levels.clear();
		const way = wayTo(file.at);
		for (const at of [...this.#files.keys()]) if (!way.includes(at)) this.#files.delete(at);
		this.#files.set(file.at, file);
		const fitted = this.#fit(was);
		if (stillFits(now.ground, this.#frame, fitted)) {
			now.fit = fitted;
			now.fitted = was.fitted;
		}
		this.#painter?.share(was.shape, now.shape);
		this.#levels.set(file.at, now);
		// Names go with their summits
		const paths = now.ground.places.map((p) => {
			const to = { ...p.peak };
			const from = was.ground.by.get(p.id)?.peak ?? { ...to, y: 0 };
			return { p, from: { ...from }, to };
		});
		const window = this.#look?.toWindow ?? WHOLE;
		const look: Look = {
			from: was,
			to: now,
			fromWindow: window,
			toWindow: window,
			mix: 0,
			reach: this.#look?.reach ?? 1
		};
		this.#look = look;
		this.#changing = true;
		for (const { p, from } of paths) p.peak = { ...from };
		this.#on.onground(now.ground);
		await this.#go(CHANGE, (t) => {
			look.mix = t;
			for (const { p, from, to } of paths)
				p.peak = {
					x: from.x + (to.x - from.x) * t,
					y: from.y + (to.y - from.y) * t,
					z: from.z + (to.z - from.z) * t
				};
			this.#aimCamera();
			this.names(false);
		});
		this.#changing = false;
		if (this.#gone) return;
		this.#look = { ...look, from: now, mix: 1 };
		this.#painter?.free(was.shape);
		this.names();
		this.#wake();
	}

	/** Goes to a level: up until both can be seen, then down. False where it is not there. */
	async travel(to: string): Promise<boolean> {
		if (this.#changing) await this.#move?.end;
		clearTimeout(this.#wait);
		this.#pinned = false;
		this.#over = null;
		this.light(null);
		const trip = (this.#trip = {});
		if (!(await this.#need(to)) || this.#trip !== trip || this.#gone) return false;
		if (!this.#look) {
			this.#at = to;
			return true;
		}
		await this.#ready(to);
		if (this.#trip !== trip || this.#gone) return false;
		const legs: [from: string, to: string][] = [];
		let at = this.#at;
		while (at && !`${to}/`.startsWith(`${at}/`)) legs.push([at, (at = above(at))]);
		for (const id of to.slice(at.length).split('/').filter(Boolean))
			legs.push([at, (at = inside(at, id))]);
		for (const [from, next] of legs) {
			await this.#fly(from, next, legs.length > 2 ? FLIGHT * 0.65 : FLIGHT);
			if (this.#trip !== trip || this.#gone) return false;
		}
		return true;
	}

	/** Points at a place, which sends its light to what depends on it. `keep` holds it when the pointer leaves. */
	point(id: string | null, keep = false): void {
		if (this.#move) return;
		if (id === this.#over || (!id && this.#pinned && !keep)) {
			this.#pinned ||= keep;
			return;
		}
		this.#pinned = keep && !!id;
		this.#over = id;
		clearTimeout(this.#wait);
		this.#on.onpoint(id);
		// What an answer lit stays lit under the pointer
		if (this.#quiet) return;
		if (!id) {
			this.#wait = window.setTimeout(() => this.light(null), 60);
			return;
		}
		this.#wait = window.setTimeout(
			() => {
				const file = this.#ground?.file;
				if (file) this.light({ from: id, to: file.reach[id] ?? [] });
			},
			this.#calmly ? 0 : 110
		);
	}

	/** Lets go of what a touch or an answer holds. */
	release(): void {
		this.#pinned = false;
		this.point(null);
	}

	/** Lights what depends on a place, or what an answer names, and with `hush` quietens the rest. */
	light(light: Light | null, hush = false): void {
		this.#painter?.dark();
		this.#exits = [];
		this.#quiet = !!light && hush;
		const level = this.#look?.to;
		if (!level || !this.#painter) return;
		const outside = (light && !light.named && level.ground.file.out?.[light.from]) || [];
		if (light) this.#exits = outside.flatMap(([to, things]) => this.#exit(to, things));
		const glow = light && glowFrom(level.ground, { ...light, away: this.#exits });
		if (!light || !glow) {
			this.#litAt = null;
			this.#painter.reach(level.shape, null, 1);
			this.#on.onlit(null);
			this.#wake();
			return;
		}
		this.#source = glow.source;
		this.#painter.light(glow.field, this.#calmly ? [] : glow.motes, glow.ways);
		this.#painter.reach(level.shape, glow.dots, light.named ? 1.8 : 1);
		this.#litAt = performance.now() - (this.#calmly ? 2 * LIGHT : 0);
		this.#on.onlit({ from: placeOf(light.from), places: glow.lit, exits: this.#exits });
		this.#wake();
	}

	/** Lets these places stir once, as something happens in them now. Nothing does where nothing may move, nor under a light. */
	stir(spots: string[]): void {
		const ground = this.#ground;
		const stirring = this.#stirAt !== null && performance.now() - this.#stirAt < STIR;
		if (!ground || !spots.length || stirring || this.#calmly || this.#move || this.#litAt !== null)
			return;
		this.#stirs.fill(0);
		for (const [i, at] of [...new Set(spots)].slice(0, STIRS).entries()) {
			const spot = ground.at.get(at) ?? ground.by.get(at);
			if (!spot) continue;
			const { x, z, r } = spot;
			const top = Math.max(ground.heightAt(x, z), ground.by.get(at)?.peak.y ?? 0);
			this.#stirs.set([x, z, r, top], i * 4);
		}
		this.#stirAt = performance.now();
		this.#wake();
	}

	/** Shows one of the three marks strongly and the others hardly, or all alike. */
	lens(lens: Lens): void {
		this.#wanted =
			lens === 'wrong'
				? [1.25, 0, 0.5]
				: lens === 'new'
					? [0, 1.3, 0.5]
					: lens === 'mist'
						? [0, 0, 1.25]
						: [1, 1, 1];
		this.#wake();
	}

	/** Reads the theme's colours again. */
	recolour(): void {
		this.#ink = null;
		this.#wake();
	}

	/** The pointer is here, or has left. It gives the place it is over. */
	pointer(e: { clientX: number; clientY: number } | null): string | null {
		let found: string | null = null;
		if (e) {
			const r = this.#stage.getBoundingClientRect();
			const [x, y] = [e.clientX - r.left, e.clientY - r.top];
			this.#aim = [(x / r.width - 0.5) * 0.2, (y / r.height - 0.5) * 0.08];
			found = this.#pick(x, y);
		} else this.#aim = [0, 0];
		this.#wake();
		return found;
	}

	/** The name nearest in the direction of an arrow key. */
	beside(id: string, dx: number, dy: number): string | null {
		const from = this.#ground?.by.get(id);
		if (!from) return null;
		const [x, y] = this.#onScreen(from.peak.x, from.peak.y * RISE, from.peak.z);
		let best: string | null = null;
		let least = Infinity;
		for (const p of this.#ground?.places ?? []) {
			const [u, v] = this.#onScreen(p.peak.x, p.peak.y * RISE, p.peak.z);
			const along = (u - x) * dx + (v - y) * dy;
			const off = Math.abs((u - x) * dy) + Math.abs((v - y) * dx);
			if (p === from || along <= 4 || along + off * 2 >= least) continue;
			least = along + off * 2;
			best = p.id;
		}
		return best;
	}

	/** Puts each name over its place. Names are the elements with data-at, and exits those with data-exit. */
	names(settled = true): void {
		const ground = this.#ground;
		if (!ground || !this.#frame.width || (this.#move && settled)) return;
		const stage = this.#stage.getBoundingClientRect();
		const elements = new Map<string, HTMLElement>();
		const tags: Tag[] = [];
		for (const el of this.#stage.querySelectorAll<HTMLElement>('[data-at]')) {
			const at = el.dataset.at ?? '';
			const foot = this.#foot(ground, at, el.dataset.pin !== undefined);
			if (!foot) continue;
			const [x, y] = this.#onScreen(foot.x, foot.y * RISE * ease(this.#risen) + 0.03, foot.z);
			const key = `${this.#at} ${el.dataset.pin ?? ''}${at}`;
			elements.set(key, el);
			tags.push({
				key,
				place: placeOf(at),
				x,
				y,
				width: el.offsetWidth,
				height: el.offsetHeight,
				rank: Number(el.dataset.rank),
				waits: el.dataset.waits !== undefined
			});
		}
		const page = this.#stage.parentElement?.getBoundingClientRect() ?? stage;
		const inset = Math.max(4, page.left - stage.left);
		const taken = (this.#o.taken?.() ?? []).map((e): Box => {
			const r = e.getBoundingClientRect();
			return [
				r.left - stage.left - 8,
				r.top - stage.top - 4,
				r.right - stage.left + 8,
				r.bottom - stage.top + 4
			];
		});
		const { width, height } = this.#frame;
		const stood = settled ? this.#stood : new Map(this.#stood);
		for (const [key, put] of putTags(tags, { width, height, inset }, taken, stood)) {
			const el = elements.get(key) as HTMLElement;
			el.toggleAttribute('data-out', !put.shown);
			el.style.transform = `translate(${put.x.toFixed(1)}px, ${put.y.toFixed(1)}px)`;
			el.style.setProperty('--stem', `${put.stem.toFixed(1)}px`);
			el.style.setProperty('--foot', `${put.foot.toFixed(1)}px`);
		}
		for (const el of this.#stage.querySelectorAll<HTMLElement>('[data-exit]')) {
			const exit = this.#exits[Number(el.dataset.exit)];
			if (!exit) continue;
			const [x, y] = this.#onScreen(exit.x, 0.03, exit.z);
			const left = Math.max(6, Math.min(width - el.offsetWidth - 6, x - el.offsetWidth / 2));
			const down = Math.max(8, Math.min(height - 26, y - 10));
			el.style.transform = `translate(${left.toFixed(1)}px, ${down.toFixed(1)}px)`;
		}
	}

	destroy(): void {
		this.#gone = true;
		this.#rest();
		clearTimeout(this.#wait);
		this.#stop.abort();
		this.#sizes.disconnect();
		this.#sight.disconnect();
		this.#move?.done();
		this.#painter?.end();
		this.#painter = null;
		this.#canvas.remove();
	}

	/** Reads the file of a level and of every level on the way to it. */
	async #need(at: string): Promise<LandFile | null> {
		for (const one of wayTo(at)) {
			if (this.#files.has(one)) continue;
			const file = await this.#o.source(one);
			if (!file) return null;
			this.#files.set(one, file);
		}
		return this.#files.get(at) ?? null;
	}

	/** A canvas that had one kind of context can't have the other, so the painter gets a new one. */
	#fresh(): HTMLCanvasElement {
		this.#canvas.remove();
		return (this.#canvas = document.createElement('canvas'));
	}

	#place(canvas: HTMLCanvasElement): void {
		canvas.setAttribute('aria-hidden', 'true');
		canvas.addEventListener('webglcontextlost', (e) => {
			e.preventDefault();
			if (!this.#gone) this.#giveWay();
		});
		this.#stage.prepend(canvas);
	}

	/** The graphics card can't go on: the still takes over. */
	#giveWay(): void {
		this.#rest();
		this.#levels.clear();
		this.#place(this.#fresh());
		this.#painter = stillPainter(this.#canvas);
		this.#risen = 1;
		const move = this.#move;
		this.#move = null;
		move?.step(1);
		move?.done();
		this.#frame.width = 0;
		this.#look = null;
		this.#resize();
	}

	/** Takes the stage's size. False where there is none, as while the list is read. */
	#measure(): boolean {
		const width = this.#stage.clientWidth;
		const height = this.#stage.clientHeight;
		if (!width || !height) return false;
		const tall = width / height < 1.15;
		this.#scale = Math.min(this.#plain || this.still ? 1 : 2, devicePixelRatio || 1);
		this.#canvas.width = Math.round(width * this.#scale);
		this.#canvas.height = Math.round(height * this.#scale);
		this.#frame = {
			width,
			height,
			tall,
			half: tall ? { x: 1, z: 1.2 } : HALF,
			fromAbove: tall || this.still
		};
		return true;
	}

	#resize(): void {
		const { width, height, tall: was } = this.#frame;
		const same = width === this.#stage.clientWidth && height === this.#stage.clientHeight;
		if (!this.#painter || (this.#look && same) || !this.#measure()) return;
		const { half, tall } = this.#frame;
		if (this.#look && was === tall) {
			this.#wake();
			this.#draw(performance.now());
			this.names();
			return;
		}
		for (const level of this.#levels.values()) this.#painter.free(level.shape);
		this.#levels.clear();
		atOnce(this.#painter.prepare(half, tall || this.#plain));
		this.#show();
	}

	#show(): void {
		this.#on.onground(this.#stand(this.#at).ground);
		this.#wake();
		this.#draw(performance.now());
		this.names();
	}

	/** Shows one level by itself and tells the page. */
	/** Stands at a level. Whoever calls it tells of the ground. */
	#stand(at: string): Level {
		const level = this.#level(at);
		this.#at = at;
		this.#look = {
			from: level,
			to: level,
			fromWindow: WHOLE,
			toWindow: WHOLE,
			mix: 1,
			reach: 1
		};
		this.#aimCamera();
		return level;
	}

	*#shape(file: LandFile): Pieces<Level> {
		const { half, tall } = this.#frame;
		const ground = yield* shaping(file, half, tall ? 150 : 220, tall ? 180 : 162);
		yield;
		return { ground, shape: (this.#painter as Painter).load(ground) };
	}

	/** Shapes a level and the ones on the way to it before they are needed, so that going there doesn't stutter. */
	async #ready(at: string): Promise<void> {
		for (const one of wayTo(at)) {
			const file = this.#files.get(one);
			if (!file || this.#levels.has(one) || !this.#painter) continue;
			const { tall } = this.#frame;
			const level = await inPieces(this.#shape(file));
			// Turned over or changed meanwhile, it is shaped when it is needed
			if (tall !== this.#frame.tall || this.#files.get(one) !== file || this.#levels.has(one))
				this.#painter?.free(level.shape);
			else this.#levels.set(one, level);
		}
	}

	#level(at: string): Level {
		let level = this.#levels.get(at);
		if (!level) {
			level = atOnce(this.#shape(this.#files.get(at) as LandFile));
			this.#levels.set(at, level);
		}
		return level;
	}

	async #fly(from: string, to: string, lasts: number): Promise<void> {
		const down = to.length > from.length;
		const outer = this.#level(down ? from : to);
		const inner = this.#level(down ? to : from);
		const door = outer.ground.by.get((down ? to : from).split('/').at(-1) as string) as Lying;
		const [w, d] = door.inner;
		await this.#go(lasts, (t) => {
			const e = down ? t : 1 - t;
			// Both sizes shrink by the same share each moment, so the flight looks even
			const size = [w ** e, d ** e];
			const x = (door.x * (1 - size[0])) / (1 - w);
			const z = (door.z * (1 - size[1])) / (1 - d);
			this.#look = {
				from: outer,
				to: inner,
				fromWindow: [x, z, size[0], size[1]],
				toWindow: [(x - door.x) / w, (z - door.z) / d, size[0] / w, size[1] / d],
				mix: smoothstep(0.3, 0.9, e),
				reach: 1 + 0.45 * smoothstep(0, 0.2, Math.min(e, 1 - e))
			};
		});
		if (!this.#gone) this.#on.onground(this.#stand(to).ground);
	}

	/** Moves something over a while, or at once where nothing should move. */
	#go(lasts: number, step: (t: number) => void): Promise<void> {
		if (this.#calmly) {
			step(1);
			this.#draw(performance.now());
			return Promise.resolve();
		}
		let done = () => {};
		const end = new Promise<void>((resolve) => (done = resolve));
		this.#move = { start: performance.now(), lasts, step, done, end };
		this.#wake();
		return end;
	}

	/** Where a place outside this level lies as seen from here. `to` is its path from the top. */
	#exit(to: string, things: number): Lit['exits'] {
		const file = this.#files.get(above(to));
		const place = file?.places.find((p) => p.id === to.split('/').at(-1));
		if (!place) return [];
		const at = above(to);
		const outer = this.#level(at).ground;
		const lying = outer.by.get(place.id) as Lying;
		let [x, z] = [lying.x, lying.z];
		let level = at;
		for (const id of this.#at.slice(at.length).split('/').filter(Boolean)) {
			const door = this.#level(level).ground.by.get(id) as Lying;
			x = (x - door.x) / door.inner[0];
			z = (z - door.z) / door.inner[1];
			level = inside(level, id);
		}
		const { half } = this.#frame;
		const edge = Math.min(
			(half.x * 1.04) / Math.max(1e-6, Math.abs(x)),
			(half.z * 0.98) / Math.max(1e-6, Math.abs(z))
		);
		return [{ name: place.name, things, x: x * edge, z: z * edge }];
	}

	#fit(level: Level): Fit {
		const { width, height } = this.#frame;
		const size = `${width}x${height}`;
		if (!level.fit || level.fitted !== size) {
			level.fit = fit(level.ground, this.#frame);
			level.fitted = size;
		}
		return level.fit;
	}

	#aimCamera(): void {
		if (!this.#look) return;
		const { from, to, mix } = this.#look;
		const a = this.#fit(from);
		const b = this.#fit(to);
		const between = a.map((v, i) => v + (b[i] - v) * mix) as Fit;
		this.#camera = camera(this.#frame, between, this.#turn, this.#nod);
	}

	#foot(ground: Ground, at: string, pin: boolean): { x: number; y: number; z: number } | null {
		if (!pin) return ground.by.get(at)?.peak ?? null;
		const spot = ground.at.get(at) ?? ground.by.get(at);
		return spot ? { x: spot.x, z: spot.z, y: ground.heightAt(spot.x, spot.z) } : null;
	}

	#onScreen(x: number, y: number, z: number): [number, number] {
		const [cx, cz, w, d] = this.#look?.toWindow ?? WHOLE;
		const [u, v] = project(this.#camera, (x - cx) / w, y, (z - cz) / d);
		return [(u * 0.5 + 0.5) * this.#frame.width, (0.5 - v * 0.5) * this.#frame.height];
	}

	#pick(mx: number, my: number): string | null {
		const ground = this.#ground;
		if (!ground || this.#move) return null;
		let best: string | null = null;
		let least = 1;
		for (const p of ground.places) {
			const [x, y] = this.#onScreen(p.x, ground.heightAt(p.x, p.z) * RISE * 0.55, p.z);
			const [right] = this.#onScreen(p.x + p.r, 0, p.z);
			const [, front] = this.#onScreen(p.x, 0, p.z + p.r);
			const [, foot] = this.#onScreen(p.x, 0, p.z);
			const [, top] = this.#onScreen(p.peak.x, p.peak.y * RISE, p.peak.z);
			const deep = Math.max(10, front - foot);
			const rx = Math.max(12, Math.abs(right - x) * 0.95);
			const ry = my < y ? Math.max(deep, y - top) : deep * 1.1;
			const d = ((mx - x) / rx) ** 2 + ((my - y) / ry) ** 2;
			if (d >= least) continue;
			least = d;
			best = p.id;
		}
		return best;
	}

	#wake(): void {
		this.#woken = performance.now();
		if (this.#request || !this.#look || !this.#painter) return;
		if (document.hidden || this.#outOfSight || this.#gone) return;
		this.#before = performance.now();
		this.#request = requestAnimationFrame((now) => this.#tick(now));
	}

	#rest(): void {
		cancelAnimationFrame(this.#request);
		this.#request = 0;
	}

	#tick(now: number): void {
		this.#request = 0;
		if (!this.#look) return;
		const passed = Math.max(0, now - this.#before);
		const seconds = Math.min(0.05, passed / 1000);
		this.#before = now;
		const calm = this.#calmly;
		let busy = !!this.#move;
		let turned = false;

		const move = this.#move;
		if (move) {
			const t = (now - move.start) / move.lasts;
			move.step(ease(t));
			if (t >= 1) {
				this.#move = null;
				move.done();
			}
		}
		const lit = this.#litAt !== null && now - this.#litAt < LIGHT;
		const awake = now - this.#woken < AWAKE;
		// A light or a flight ends it, so that only one thing at a time asks to be looked at
		if (this.#stirAt !== null && (move || this.#litAt !== null || now - this.#stirAt >= STIR))
			this.#stirAt = null;
		if (this.#stirAt !== null) busy = true;
		if (calm) this.#risen = 1;
		else {
			const follow = 1 - Math.exp(-seconds * 3.2);
			const turn = (this.#aim[0] - this.#turn) * follow;
			const nod = (this.#aim[1] - this.#nod) * follow;
			this.#turn += turn;
			this.#nod += nod;
			if (Math.abs(turn) + Math.abs(nod) > 2e-5) busy = turned = true;
			if (this.#risen < 1) {
				this.#risen = Math.min(1, this.#risen + seconds * (1.25 - this.#risen) * 1.15);
				busy = turned = true;
			}
			// The mist drifts while somebody is here and slows to a stop when they rest
			this.#flow += (+(lit || awake || busy) - this.#flow) * (1 - Math.exp(-seconds * 2.2));
			if (this.#flow > 0.02) busy = true;
			this.#drift += seconds * this.#flow;
		}
		const near = (rate: number) => (calm ? 1 : 1 - Math.exp(-seconds * rate));
		const hush = +(this.#quiet && this.#litAt !== null);
		this.#hushed += (hush - this.#hushed) * near(3);
		if (Math.abs(hush - this.#hushed) > 0.004) busy = true;
		this.#wanted.forEach((v, i) => {
			this.#gain[i] += (v - this.#gain[i]) * near(6);
			if (Math.abs(v - this.#gain[i]) > 0.004) busy = true;
		});
		this.#draw(now);
		if (turned && !this.#move) this.names();

		if (passed > SLOW && !this.still) this.#late++;
		else this.#late = Math.max(0, this.#late - 0.25);
		if (this.#late > 30) {
			this.#late = 0;
			if (this.#plain) {
				this.#giveWay();
				return;
			}
			this.#plain = true;
			this.#look = this.#move ? this.#look : null;
			if (!this.#look) this.#resize();
		}
		if ((busy || (!calm && (lit || awake))) && !this.#request)
			this.#request = requestAnimationFrame((next) => this.#tick(next));
	}

	#draw(now: number): void {
		if (!this.#look || !this.#painter) return;
		if (!this.#ink) {
			const read = readInk(this.#stage);
			this.#ink = read.ink;
			this.#dark = read.dark;
		}
		this.frames++;
		this.#aimCamera();
		const { from, to, ...look } = this.#look;
		const flying = !!this.#move && !this.#changing;
		this.#painter.draw({
			...look,
			from: from.shape,
			to: to.shape,
			camera: this.#camera,
			half: this.#frame.half,
			scale: this.#scale * (this.#frame.tall ? 0.8 : 1),
			dark: this.#dark,
			ink: this.#ink,
			gain: this.#gain,
			risen: ease(this.#risen) * 0.999 + 0.001,
			drift: this.#drift,
			lit: this.#litAt === null || flying ? -1 : (now - this.#litAt) / 1000,
			hush: this.#hushed,
			source: this.#source,
			stirs: this.#stirs,
			stirred: this.#stirAt === null ? -1 : Math.max(0, now - this.#stirAt) / STIR
		});
	}
}
