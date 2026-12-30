import type { Ground } from './ground.ts';
import type { Mote, Way } from './glow.ts';
import type { Pieces } from './pieces.ts';

export type Colour = [number, number, number];

/** The colours of the land, taken from the theme. */
export interface Ink {
	paper: Colour;
	ink: Colour;
	soil: Colour;
	shade: Colour;
	lit: Colour;
	ring: Colour;
	/** The heavier ring that marks each step of ten. */
	step: Colour;
	mist: Colour;
	gold: Colour;
	heat: Colour;
	bad: Colour;
	go: Colour;
}

/** One level made ready to draw. Each painter keeps what it needs beside the ground. */
export interface Shape {
	ground: Ground;
}

/** What a frame of one level is seen through: its middle and its size beside the frame. */
export type Window = [x: number, z: number, width: number, depth: number];

export interface Scenery {
	/** Drawn together while one turns into the other: a change, or going in. */
	from: Shape;
	to: Shape;
	fromWindow: Window;
	toWindow: Window;
	/** How far from the one to the other, 0 to 1. */
	mix: number;
	/** How much wider than the frame the ground is drawn while the view moves. */
	reach: number;
	camera: Float32Array;
	half: { x: number; z: number };
	/** Pixels of the canvas for one of the page. */
	scale: number;
	dark: boolean;
	ink: Ink;
	/** How strongly red, gold and mist show. */
	gain: [red: number, gold: number, mist: number];
	/** 0 to 1 while the land rises for the first time. */
	risen: number;
	/** Seconds the mist has drifted. */
	drift: number;
	/** Seconds since something was lit, or -1. */
	lit: number;
	/** 0 to 1: how quiet everything that isn't lit is. */
	hush: number;
	source: [number, number];
	/** Places that something happens in now: middle, reach and height, four numbers each. */
	stirs: Float32Array;
	/** 0 to 1 while they stir once, or -1. */
	stirred: number;
}

/** At most this many places stir at once. */
export const STIRS = 4;

/** Draws the land. One does it with the graphics card, the other paints a still. */
export interface Painter {
	readonly still: boolean;
	/** Makes the ground's mesh ready for a frame, coarser where `plain`. */
	prepare(half: { x: number; z: number }, plain: boolean): Pieces<void>;
	load(ground: Ground): Shape;
	/** Takes what two shapes have in common out of the first, so that it stays lit while one turns into the other. */
	share(from: Shape, to: Shape): void;
	free(shape: Shape): void;
	/** Lights dots at a time each, or none. */
	reach(shape: Shape, times: number[] | null, grow: number): void;
	light(field: Float32Array, motes: Mote[], ways: Way[]): void;
	dark(): void;
	draw(s: Scenery): void;
	end(): void;
}
