<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import PlaceTable from '#components/land/PlaceTable.svelte';
	import { LandReader, worthDrawing } from '#lib/land/api.ts';
	import type { LandFile, LandPlace } from '#lib/land/file.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import { assetRouteParams } from '#lib/mrn.ts';
	import { m } from '#lib/paraglide/messages.js';

	// What Marmot knows, drawn as a land under the ask box, or as a table where there is too little to walk between.
	let { health = null }: { health?: { label: string; href: string } | null } = $props();

	const AGAIN = 2 * 60 * 1000;

	type LandView = typeof import('#components/land/Land.svelte').default;

	let reader = new LandReader();
	let Land = $state.raw<LandView | null>(null);
	let whole = $state.raw<LandFile | null>(null);
	let newest = $state.raw<LandFile | null>(null);
	let showing = $state<'waiting' | 'land' | 'table' | 'none'>('waiting');

	/** The address holds only the ids of places, never what they are called. */
	const at = $derived(page.url.searchParams.get('land') ?? '');

	const link = (to: string) => (to ? `${resolve('/')}?land=${to}` : resolve('/'));
	const open = (place: LandPlace) => {
		const route = assetRouteParams(place.mrn);
		return route && resolve('/discover/[type]/[service]/[name]', route);
	};

	async function start() {
		try {
			whole = await reader.read('', true);
		} catch {
			whole = null;
		}
		if (!whole || whole.places.length === 0) showing = 'none';
		else if (!worthDrawing(whole)) showing = 'table';
		else {
			Land ??= (await import('#components/land/Land.svelte')).default;
			showing = 'land';
		}
	}

	async function load(to: string): Promise<LandFile | null> {
		const file = await reader.read(to).catch(() => null);
		// A place that is gone or was never this person's leads back to the whole
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved by link()
		if (!file && to) goto(link(''), { replace: true, reset: false });
		return file;
	}

	/** Nothing may move under somebody's hand, nor beside an open chat. */
	let inside = false;
	async function again() {
		if (document.hidden || inside || assistant.open) return;
		if (showing !== 'land') return start();
		const from = at;
		const file = await reader.read(from, true).catch(() => null);
		if (file && from === at && !inside && !assistant.open) newest = file;
	}

	onAccessChange(() => {
		reader = new LandReader();
		start();
	});

	onMount(() => {
		// Nothing of it is asked for or loaded before the page itself stands
		let paint = requestAnimationFrame(() => {
			paint = requestAnimationFrame(() => start());
		});
		const every = setInterval(again, AGAIN);
		return () => {
			cancelAnimationFrame(paint);
			clearInterval(every);
		};
	});
</script>

<svelte:document onvisibilitychange={again} />

{#if showing === 'land' && Land}
	<div
		role="presentation"
		onpointerenter={() => (inside = true)}
		onpointerleave={() => (inside = false)}
		onfocusin={() => (inside = true)}
		onfocusout={() => (inside = false)}
	>
		<Land {at} {load} file={newest} {link} {open} {health} />
	</div>
{:else if showing === 'table' && whole}
	<section aria-label={m.land_heading()}>
		<PlaceTable file={whole} hrefOf={(p) => (p.open ? null : open(p))} />
		<p>{m.land_small()}</p>
	</section>
{:else if showing === 'waiting'}
	<div class="room"></div>
{/if}

<style>
	p {
		margin: var(--space-2) 0 0;
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.room {
		block-size: min(clamp(21rem, 60vh, 41rem), 68cqi);
	}
</style>
