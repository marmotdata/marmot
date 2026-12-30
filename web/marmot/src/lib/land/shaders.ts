import { STIRS } from './painter.ts';

// The land's shaders. Two levels are bound at once, A and B, and `mx` says how far the one has become the other.

const HEAD = `#version 300 es
precision highp float;
precision highp sampler2D;
uniform sampler2D A0, A1, B0, B1, W;
uniform vec4 mA, mB, box;
uniform mat4 P;
uniform float hush, ext, mx, risen, time, tw, dpr, HY, dark;
uniform vec3 gain;
uniform vec2 src, px;
uniform vec3 paper, soil, heat, shade, lit, ring, ring5, mist, bad, go, gold, ink;
vec2 uvA(vec2 g) { return (mA.xy + g * mA.zw) / box.xy * .5 + .5; }
vec2 uvB(vec2 g) { return (mB.xy + g * mB.zw) / box.zw * .5 + .5; }
float chance(vec2 p) { p = fract(p * vec2(123.34, 456.21)); p += dot(p, p + 45.32); return fract(p.x * p.y); }
float within(vec2 u) { vec2 a = step(vec2(0.), u) * step(u, vec2(1.)); return a.x * a.y; }
`;

// The ground at a spot: a is height, its slope and how surely there is land; b is mist, red, gold and furrow
const ground = (sample: string) => `
vec4 soft(sampler2D s, vec2 uv) {
	vec2 n = vec2(textureSize(s, 0)), p = uv * n - .5, f = fract(p); p -= f;
	vec2 a = f * f, b = a * f, w0 = (1. - 3. * f + 3. * a - b) / 6., w1 = (4. - 6. * a + 3. * b) / 6., w3 = b / 6., w2 = 1. - w0 - w1 - w3;
	vec2 g0 = w0 + w1, g1 = w2 + w3, o0 = (p - .5 + w1 / g0) / n, o1 = (p + 1.5 + w3 / g1) / n;
	return (texture(s, vec2(o0.x, o0.y)) * g0.x + texture(s, vec2(o1.x, o0.y)) * g1.x) * g0.y
		+ (texture(s, vec2(o0.x, o1.y)) * g0.x + texture(s, vec2(o1.x, o1.y)) * g1.x) * g1.y;
}
void land(vec2 g, out vec4 a, out vec4 b) {
	vec2 u = uvA(g); float i = within(u);
	a = vec4(0.); b = vec4(0.);
	if (mx < 1.) { a = ${sample}(A0, u) * i; b = texture(A1, u) * i; }
	if (mx > 0.) { vec2 v = uvB(g); float k = within(v); a = mix(a, ${sample}(B0, v) * k, mx); b = mix(b, texture(B1, v) * k, mx); }
}
const vec3 LIGHT = vec3(-.82, .52, .12);
float flatSun() { return .52 / length(LIGHT); }
float sun(vec4 a) {
	vec3 n = normalize(vec3(-a.y * HY * risen * 1.25, 1., -a.z * HY * risen * 1.7));
	return clamp(dot(n, normalize(LIGHT)), 0., 1.);
}
float surface(vec4 a) { return a.x * HY * risen + a.w * .03; }
`;

const DOT = (body: string, inputs = '') => `#version 300 es
precision highp float;
in vec4 c;
${inputs}
out vec4 o;
void main() { float a; ${body} o = vec4(c.rgb * a, a); }`;

const LAND_VERTEX = `${HEAD}${ground('texture')}
in vec2 p; out vec2 g;
void main() { g = p * ext; vec4 a, b; land(g, a, b); gl_Position = P * vec4(g.x, surface(a), g.y, 1.); }`;

const LAND_FRAGMENT = `${HEAD}${ground('soft')}
uniform vec4 stir[${STIRS}]; uniform float st;
in vec2 g; out vec4 o;
float line(float q, float width) { return 1. - smoothstep(.1, dpr * width, abs(fract(q - .5) - .5) / max(fwidth(q), 1e-4)); }
void main() {
	vec4 a, b; land(g, a, b);
	float s = sun(a), fog = b.x * gain.z, up = clamp((s - flatSun()) * 2.6, 0., 1.), down = clamp((flatSun() - s) * 2.1, 0., 1.);
	vec3 c = mix(paper, soil, smoothstep(.1, .6, a.w));
	c = mix(c, shade, down * mix(.26, .75, dark) * (1. - fog * .85) * risen);
	c = mix(c, lit, up * mix(.9, .36, dark) * (1. - fog * .85) * risen);
	// Six heavy rings to the top, each ten times more than the one below, with three light ones between
	float clear = 1. - smoothstep(.05, .7, fog) * .93, q = a.x * 24., w = fwidth(q);
	c = mix(c, ring, line(q, .9) * clamp(1.35 - w * 2.3, 0., 1.) * step(.6, q) * clear * mix(.42, .34, dark));
	c = mix(c, ring5, line(q / 4., 1.1) * step(3., q) * clear * .5 * clamp(1.6 - w * .8, 0., 1.));
	// On low ground finer ones, or it would show nothing
	float q2 = a.x * 66., low = 1. - smoothstep(.09, .17, a.x);
	c = mix(c, ring, line(q2, .8) * step(.6, q2) * low * clear * clamp(1.4 - fwidth(q2) * 1.4, 0., 1.) * mix(.5, .34, dark));
	c = mix(c, ring5, (1. - smoothstep(.1, dpr * 1.1, abs(a.w - .42) / max(fwidth(a.w), 1e-4))) * mix(.42, .4, dark) * (1. - fog * .8));
	c = mix(c, mix(paper, ring, mix(.12, 0., dark)), smoothstep(.25, .95, b.w) * mix(.85, .75, dark));
	c = mix(c, mist, fog * mix(.86, .2, dark));
	c = mix(c, gold, b.z * gain.y * (.4 + .6 * up) * (1. - fog) * mix(.62, .5, dark));
	// Where Marmot is at work the rings warm once from the foot to the top, as if walked
	if (st >= 0.) {
		float rings = max(line(q, 1.2) * step(.6, q), line(q2, 1.) * low * step(.6, q2)), on = 0.;
		for (int i = 0; i < ${STIRS}; i++) {
			if (stir[i].z <= 0.) continue;
			float d = distance(g, stir[i].xy) / stir[i].z, rise = a.x / max(stir[i].w, .02);
			on = max(on, exp(-d * d * 1.1) * (.3 + .7 * exp(-pow((rise - st * 1.5 + .2) / .4, 2.))));
		}
		c = mix(c, go, on * sin(st * 3.1416) * (.08 + .36 * rings));
	}
	c = mix(c, heat, clamp(b.y * gain.x * (.86 + .14 * sin(time * 1.3 + g.x * 3. + g.y * 5.)) * mix(.55, .72, dark), 0., .8));
	float quiet = 1.;
	if (tw >= 0.) {
		vec4 v = texture(W, uvB(g));
		quiet = 1. - clamp((v.y + v.z) * 1.4, 0., 1.);
		c = mix(c, go, v.y * smoothstep(v.x - .15, v.x + .5, tw) * mix(.36, .42, dark));
		c = mix(c, mix(go, lit, .35), v.z * mix(.30, .34, dark) * smoothstep(0., .35, tw));
		// A swell and no band: it widens as it goes, and is gone before it reaches the far side
		c = mix(c, go, exp(-pow((distance(g, src) - tw * 1.15) / (.11 + tw * .16), 2.)) * exp(-tw * .9) * smoothstep(0., .25, tw) * .17);
	}
	c = mix(c, paper, hush * .62 * quiet);
	// The land fades out before the ground's own edge can show
	float al = smoothstep(.015, .42, a.w); vec2 rim = abs(g) / (box.zw * max(ext, 1.001));
	if (ext > 1.02) al *= 1. - smoothstep(.86, 1., max(rim.x, rim.y));
	float far = 1. - smoothstep(.25, 1., length(g / box.zw)), under = far * far * mix(.7, .95, dark) * risen;
	c = mix(mix(paper, soil, mix(.8, .72, dark)), c, al); al = max(al, under);
	o = vec4(c * al, al);
}`;

// Grains lie on the shaded slopes in light themes and on the lit ones in dark. Over mist they come loose
const GRAIN_VERTEX = `${HEAD}${ground('texture')}
in vec2 p0; out vec4 c;
void main() {
	vec2 p = p0 * ext; vec4 a, b; land(p, a, b);
	float r = chance(p0 * 7.3), r2 = chance(p0 * 3.1 + 2.7), fog = b.x * gain.z, s = sun(a), down = clamp((flatSun() - s) * 1.9, 0., 1.), up = clamp((s - flatSun()) * 2.2, 0., 1.);
	float low = smoothstep(.04, .2, a.x), thick = mix(.13 + .75 * down * mix(.35, 1., low), .24 + .85 * up * mix(.6, 1., low), dark), loose = smoothstep(.25, .75, fog);
	float drift = time * .05 * (.4 + r); vec2 at = p + loose * vec2(sin(drift + r * 40.), cos(drift * .8 + r2 * 40.)) * .035;
	float y = surface(a) + .004 + loose * (.015 + .17 * r2 * r2 * (1. + .25 * sin(time * .4 + r * 30.))) + (1. - risen) * r2 * .25;
	float sea = 1. - smoothstep(.2, .42, a.w), edge = 1. - smoothstep(.55, 1.02, length(p / box.zw));
	float keep = mix(step(r, mix(thick, .62, loose)), step(r, .10), sea) * step(b.w, .5);
	vec3 k = mix(mix(ring5, ink, .35 + .3 * down), mix(ring5, lit, .25 + .75 * up), dark);
	k = mix(k, mix(ink, paper, mix(.45, .28, dark)), loose);
	k = mix(k, mix(gold, ink, .12 * (1. - dark)), clamp(b.z * gain.y * 1.3, 0., 1.) * (1. - sea));
	k = mix(k, bad, clamp(b.y * gain.x * 2., 0., 1.));
	float al = mix(mix(.55 + .35 * down, .42 + .58 * up, dark), .62 * (1. - r2 * .5), loose); al = mix(al, .34 * edge, sea);
	if (sea > .5) { k = ring; y += .006 * sin(time * .5 + p.x * 5. + p.y * 3.); }
	if (tw >= 0.) {
		vec4 v = texture(W, uvB(p)); float on = max(v.y * smoothstep(v.x - .15, v.x + .5, tw), v.z * smoothstep(0., .35, tw));
		k = mix(k, go, on); al = mix(al, .95, on * .7) * (1. - hush * .62 * (1. - on));
	}
	c = vec4(k, al * keep);
	gl_Position = keep < .5 ? vec4(2., 2., 2., 1.) : P * vec4(at.x, y, at.y, 1.);
	gl_PointSize = dpr * (1.02 + .5 * r + loose * .45);
}`;

// One dot is one thing. p is its spot, size and the time light reaches it; q says known, new, wrong and which level draws it
const SPOT_VERTEX = `${HEAD}${ground('texture')}
uniform float which;
in vec4 p; in vec4 q; out vec4 c; out float kind;
void main() {
	vec2 at = which < .5 ? (p.xy - mA.xy) / mA.zw : (p.xy - mB.xy) / mB.zw; vec4 a, b; land(at, a, b);
	float r = chance(p.xy * 9.1), un = 1. - q.x, fresh = q.y * gain.y, wrong = q.z * gain.x;
	float show = q.w > .5 ? 1. : q.w < -.5 ? 0. : which < .5 ? 1. - mx : mx;
	float y = surface(a) + .012 + un * (.03 + .1 * r) * step(.5, un), al = mix(.75, .8, dark) * (1. - un * .65), size = p.z;
	vec3 k = mix(mix(ink, ring5, .35), mix(lit, ink, .35), dark); kind = 0.;
	if (fresh > 0.) { k = gold; al = .35 + .5 * fresh; size = p.z * .8 + 1.2 * fresh; }
	if (wrong > .02) { kind = 2.; k = mix(bad, heat, .3); al = .5 + .4 * wrong + .1 * sin(time * 1.3 + r * 9.); size = p.z + 3. + 16. * wrong; }
	if (tw >= 0. && which > .5) {
		float on = p.w < 0. ? 0. : smoothstep(p.w, p.w + .35, tw);
		if (p.w >= 0.) { k = mix(k, go, on); al = mix(al, 1., on); size += on * (2.6 + 2.4 * exp(-max(0., tw - p.w) * 1.8)); } else if (kind < .5) al *= .55;
		al *= 1. - hush * .6 * (1. - on);
	}
	vec2 rim = abs(at) / (box.zw * ext);
	c = vec4(k, al * show * risen * (1. - smoothstep(.9, 1., max(rim.x, rim.y))));
	gl_Position = P * vec4(at.x, y, at.y, 1.); gl_PointSize = dpr * size;
}`;

const MIST_VERTEX = `${HEAD}${ground('texture')}
uniform float which;
in vec4 p; out vec4 c;
void main() {
	vec2 at = which < .5 ? (p.xy - mA.xy) / mA.zw : (p.xy - mB.xy) / mB.zw; at += vec2(sin(time * .09 + p.w * 6.), cos(time * .07 + p.w * 9.)) * .05;
	vec4 a, b; land(at, a, b);
	c = vec4(mist, abs(p.z) * gain.z * (p.z < 0. ? 1. : which < .5 ? 1. - mx : mx) * mix(.34, .085, dark));
	gl_Position = P * vec4(at.x, a.x * HY * risen + .07 + .06 * sin(p.w * 20.), at.y, 1.); gl_PointSize = dpr * (120. + 90. * fract(p.w * 7.7));
}`;

// A ribbon of even width on the screen. p is from and to; q is how far along, which side and the width; r is bend, dotted and start
const WAY_VERTEX = `${HEAD}${ground('texture')}
uniform float through;
in vec4 p; in vec4 q; in vec4 r; out vec4 c; out vec2 e;
vec4 along(float t) {
	vec2 d = p.zw - p.xy, at = (p.xy + d * t + vec2(-d.y, d.x) * r.x * sin(t * 3.1416) - mB.xy) / mB.zw; vec4 a, b; land(at, a, b);
	return P * vec4(at.x, surface(a) + .014, at.y, 1.);
}
void main() {
	vec4 a = along(q.x), next = along(q.x + .02), before = along(q.x - .02);
	vec2 d = (next.xy / next.w - before.xy / before.w) * px; d /= max(length(d), 1e-4);
	e = q.xy; gl_Position = a; gl_Position.xy += vec2(-d.y, d.x) * q.y * q.w * dpr / px * a.w;
	c = vec4(go, smoothstep(q.x - .04, q.x, (tw - r.z) / .9) * through * smoothstep(0., .03, q.x) * step(0., tw));
	if (r.y > .5) c.a *= -1.;
}`;

const MOTE_VERTEX = `${HEAD}${ground('texture')}
in vec4 p; in vec4 q; out vec4 c;
void main() {
	float s = clamp((tw - q.x - q.z * .05) / q.y, 0., 1.), e = s * s * (3. - 2. * s);
	vec2 d = p.zw - p.xy, aside = vec2(-d.y, d.x) * (chance(p.zw * 3. + p.xy) - .5) * .34, at = (p.xy + d * e + aside * sin(e * 3.1416) - mB.xy) / mB.zw;
	vec4 a, b; land(at, a, b);
	float on = step(.001, s) * (1. - smoothstep(.93, 1., s)) * (1. - q.z * .17) * (1. - smoothstep(box.z * .96, box.z * 1.12, abs(at.x)));
	c = vec4(go, on * .95);
	gl_Position = on > 0. ? P * vec4(at.x, surface(a) + .018 + length(d) * .11 * sin(e * 3.1416), at.y, 1.) : vec4(2., 2., 2., 1.); gl_PointSize = dpr * (3.9 - q.z * .5);
}`;

const FROM_MIDDLE = 'float d = length(gl_PointCoord - .5) * 2.;';

/** Vertex and fragment shader of each thing that is drawn. */
export const SHADERS = {
	land: [LAND_VERTEX, LAND_FRAGMENT],
	grain: [GRAIN_VERTEX, DOT(`${FROM_MIDDLE} a = c.a * (1. - smoothstep(.64, 1., d));`)],
	spot: [
		SPOT_VERTEX,
		DOT(
			`${FROM_MIDDLE} if (kind < .5) a = 1. - smoothstep(.62, 1., d); else a = max(1. - smoothstep(.14, .2, d), pow(max(0., 1. - d), 2.2) * .55); a *= c.a;`,
			'in float kind;'
		)
	],
	mist: [
		MIST_VERTEX,
		DOT(
			'vec2 v = (gl_PointCoord - .5) * vec2(2., 3.4); a = max(0., 1. - dot(v, v)); a = a * a * a * c.a;'
		)
	],
	way: [
		WAY_VERTEX,
		DOT(
			'a = abs(c.a) * (1. - smoothstep(.55, 1., abs(e.y))); if (c.a < 0.) a *= smoothstep(.3, .45, abs(fract(e.x * 26.) - .5));',
			'in vec2 e;'
		)
	],
	mote: [MOTE_VERTEX, DOT(`${FROM_MIDDLE} a = c.a * (1. - smoothstep(.5, 1., d));`)]
} as const;

export type ShaderName = keyof typeof SHADERS;
