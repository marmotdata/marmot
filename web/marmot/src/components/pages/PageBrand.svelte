<script lang="ts">
	import type { Snippet } from 'svelte';
	import { readable, type Brand } from '#lib/pages/brand.ts';
	import { m } from '#lib/paraglide/messages.js';

	// A page in the instance's brand: its logo above, its colour on whatever stands out and its font for all text. The console around it stays as it is.
	let {
		brand,
		busy = false,
		children
	}: { brand?: Brand; busy?: boolean; children: Snippet } = $props();

	const FONTS = {
		sans: '',
		serif: 'Charter, "Bitstream Charter", "Iowan Old Style", Georgia, serif',
		mono: 'var(--font-mono)'
	};
	// A text style holds its font from where it is defined, so changing the font alone would change nothing. Buttons are the console's and keep theirs.
	const STYLES = [
		'display-hero',
		'display-title',
		'display-kpi',
		'display-section',
		'heading',
		'heading-sm',
		'body',
		'body-strong',
		'dense',
		'panel-title',
		'label',
		'caption'
	];

	const look = $derived.by(() => {
		const out: string[] = [];
		if (brand?.color) {
			const both = `light-dark(${readable(brand.color, 'light')}, ${readable(brand.color, 'dark')})`;
			out.push(`--brand: ${brand.color}`);
			for (const name of ['--mm-primary', '--mm-contour', '--mm-contour-index'])
				out.push(`${name}: ${both}`);
		}
		const font = FONTS[brand?.font ?? 'sans'];
		if (font) {
			const root = getComputedStyle(document.documentElement);
			for (const name of ['text', 'display']) {
				const usual = root.getPropertyValue(`--font-${name}`).trim();
				out.push(`--font-${name}: ${font}`);
				for (const style of STYLES) {
					const value = root.getPropertyValue(`--text-${style}`);
					if (usual && value.includes(usual) && !out.some((o) => o.startsWith(`--text-${style}:`)))
						out.push(`--text-${style}: ${value.replace(usual, font)}`);
				}
			}
		}
		return out.join('; ');
	});
</script>

<article class="page" class:colored={brand?.color} aria-busy={busy} style={look}>
	{#if brand?.logo}
		<img
			class:on-light={brand.logo.lost_on_light}
			class:on-dark={brand.logo.lost_on_dark}
			src={brand.logo.image}
			alt={m.pages_brand_logo()}
		/>
	{/if}
	{@render children()}
</article>

<style>
	.page {
		display: grid;
		gap: var(--space-8);
		min-inline-size: 0;
		font: var(--text-body);
	}
	/* The one place that has the colour as it was chosen, since nothing has to be read on it */
	.colored {
		border-block-start: var(--space-1) solid var(--brand);
		padding-block-start: var(--space-6);
	}
	/* A dark colour looks like the text around it */
	.colored :global(.mm-prose a) {
		text-decoration: underline;
		text-underline-offset: 0.2em;
	}
	img {
		--ground: transparent;
		justify-self: start;
		max-inline-size: min(100%, 15rem);
		max-block-size: 3rem;
		border-radius: 1px;
		background: var(--ground);
		box-shadow: 0 0 0 var(--space-2) var(--ground);
	}
	.on-light {
		--ground: light-dark(var(--mm-text), transparent);
	}
	.on-dark {
		--ground: light-dark(transparent, var(--mm-text));
	}
	.on-light.on-dark {
		--ground: var(--mm-text-3);
	}
</style>
