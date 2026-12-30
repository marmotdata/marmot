import type { Colour, Ink } from './painter.ts';

const mix = (a: Colour, b: Colour, t: number): Colour =>
	a.map((v, i) => v + (b[i] - v) * t) as Colour;

/** The land's colours, all taken or mixed from the theme's, so that both themes keep Marmot's paper, ink and rust. */
export function readInk(el: Element): { ink: Ink; dark: boolean } {
	const style = getComputedStyle(el);
	const c = document.createElement('canvas').getContext('2d', {
		willReadFrequently: true
	}) as CanvasRenderingContext2D;
	c.canvas.width = c.canvas.height = 1;
	const of = (token: string): Colour => {
		c.fillStyle = style.getPropertyValue(token);
		c.fillRect(0, 0, 1, 1);
		const [r, g, b] = c.getImageData(0, 0, 1, 1).data;
		return [r / 255, g / 255, b / 255];
	};
	const paper = of('--mm-paper');
	const text = of('--mm-text');
	const step = of('--mm-contour-index');
	const go = of('--mm-primary');
	const danger = of('--mm-danger');
	const tint = of('--mm-primary-tint');
	const dark = paper[0] < 0.5;
	return {
		dark,
		ink: {
			paper,
			ink: text,
			ring: of('--mm-contour'),
			step,
			go,
			bad: danger,
			gold: mix(of('--mm-warning'), go, dark ? 0.15 : 0.1),
			soil: dark ? mix(paper, step, 0.15) : mix(paper, tint, 0.5),
			shade: mix(paper, step, dark ? 0.05 : 0.62),
			lit: dark ? mix(go, text, 0.35) : tint,
			heat: dark ? mix(of('--mm-danger-fill'), go, 0.18) : danger,
			mist: dark ? mix(paper, text, 0.5) : paper
		}
	};
}
