/** How the pages of this Marmot look, set once by an administrator. What is left out looks like Marmot. */
export interface Brand {
	/** The main colour as six hex digits after a #. */
	color?: string;
	font?: BrandFont;
	logo?: BrandLogo;
}

export type BrandFont = 'sans' | 'serif' | 'mono';

export interface BrandLogo {
	/** A PNG as a data address. */
	image: string;
	/** Whether some of it cannot be seen on a light or a dark page, so it needs a ground of its own there. */
	lost_on_light?: boolean;
	lost_on_dark?: boolean;
}

/** What a web page looks like, as a suggestion. */
export interface BrandFound {
	host: string;
	logos: BrandLogo[];
	/** Whether it has a logo that was left alone because it is an SVG. */
	svg_logo?: boolean;
	/** Its colours, the likeliest main one first. */
	colors: string[];
	font_name?: string;
	/** The font of ours that comes nearest to it. */
	font?: BrandFont;
}

// What a page's text stands on (--mm-paper, --mm-surface and the tint a table's row has under the pointer), the hardest to read on in each theme.
const LIGHT = '#f4f1ee';
const DARK = '#26221f';

/** The least contrast text may have with what it stands on (WCAG 2.2, AA). */
const READABLE = 4.5;

const parts = (hex: string) => [1, 3, 5].map((at) => parseInt(hex.slice(at, at + 2), 16));

function luminance(hex: string): number {
	const [r, g, b] = parts(hex).map((part) => {
		const c = part / 255;
		return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
	});
	return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

/** How far apart two colours are to the eye, from 1 for the same to 21 for black on white. */
export function contrast(a: string, b: string): number {
	const [light, dark] = [luminance(a), luminance(b)].sort((x, y) => y - x);
	return (light + 0.05) / (dark + 0.05);
}

/** The colour nearest to a chosen one that can be read on a page of the theme: the same hue, darker on light and lighter on dark. */
export function readable(color: string, theme: 'light' | 'dark'): string {
	const ground = theme === 'light' ? LIGHT : DARK;
	const end = theme === 'light' ? 0 : 255;
	for (let step = 0; ; step++) {
		const mixed = `#${parts(color)
			.map((part) => Math.round(part + ((end - part) * step) / 50))
			.map((part) => part.toString(16).padStart(2, '0'))
			.join('')}`;
		if (step === 50 || contrast(mixed, ground) >= READABLE) return mixed;
	}
}

/** What someone typed as a colour, with the # they may have left out. */
export const asColor = (text: string) =>
	(/^[0-9a-f]{6}$/i.test(text.trim()) ? `#${text.trim()}` : text.trim()).toLowerCase();

export const isColor = (text: string) => /^#[0-9a-f]{6}$/i.test(text);

/** The longest and highest a logo is kept. */
const LOGO = { width: 480, height: 120 };

/** Whether some of an image cannot be seen on a light or a dark page, as the server finds it once it is saved (lost in internal/core/imageproc/logo.go). Undefined when there is nothing on it. */
export function lost(
	pixels: ArrayLike<number>
): Pick<BrandLogo, 'lost_on_light' | 'lost_on_dark'> | undefined {
	let solid = 0;
	for (let i = 3; i < pixels.length; i += 4) solid = Math.max(solid, pixels[i]);
	if (solid < 26) return;
	let shown = 0;
	let pale = 0;
	let deep = 0;
	for (let i = 0; i < pixels.length; i += 4) {
		const opaque = pixels[i + 3];
		if (opaque < Math.floor(solid / 2)) continue;
		shown++;
		const grey = 0.299 * pixels[i] + 0.587 * pixels[i + 1] + 0.114 * pixels[i + 2];
		if ((255 - grey) * opaque < 60 * 255) pale++;
		if (grey * opaque < 85 * 255) deep++;
	}
	const all = pixels.length / 4;
	if ((all - shown) * 50 < all) return {};
	const dark = deep * 10 >= shown;
	return {
		lost_on_light: pale * 10 >= shown && (!dark || pale * 4 >= shown),
		lost_on_dark: dark
	};
}

/** An image file drawn as a PNG no larger than a logo is kept, so a large one, or an SVG, never leaves the browser as it is. Undefined for a file the browser cannot draw. */
export async function logoFromFile(file: File): Promise<BrandLogo | undefined> {
	const address = URL.createObjectURL(file);
	try {
		const image = new Image();
		image.src = address;
		await image.decode();
		const { naturalWidth: width, naturalHeight: height } = image;
		if (!width || !height) return;
		// The least the server takes, so that a smaller one is refused before it is saved
		if (file.type !== 'image/svg+xml' && Math.max(width, height) < 32) return;
		const fit = Math.min(LOGO.width / width, LOGO.height / height);
		// Only a drawing can be made larger without a loss
		const by = file.type === 'image/svg+xml' ? fit : Math.min(1, fit);
		if (Math.min(width, height) * by < 8) return;
		const canvas = document.createElement('canvas');
		canvas.width = Math.max(1, Math.round(width * by));
		canvas.height = Math.max(1, Math.round(height * by));
		const on = canvas.getContext('2d');
		if (!on) return;
		on.imageSmoothingQuality = 'high';
		on.drawImage(image, 0, 0, canvas.width, canvas.height);
		const seen = lost(on.getImageData(0, 0, canvas.width, canvas.height).data);
		return seen && { image: canvas.toDataURL('image/png'), ...seen };
	} catch {
		return;
	} finally {
		URL.revokeObjectURL(address);
	}
}
