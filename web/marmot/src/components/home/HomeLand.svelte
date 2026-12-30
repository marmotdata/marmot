<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import LearnedDrawer from './LearnedDrawer.svelte';
	import WorkingOut from './WorkingOut.svelte';
	import PlaceTable from '#components/land/PlaceTable.svelte';
	import { namedLast, type Lying } from '#lib/land/answer.ts';
	import { LandReader, readHealth, Whereabouts, whereLie, worthDrawing } from '#lib/land/api.ts';
	import { Learning } from '#lib/home/learning.svelte.ts';
	import { worthTelling } from '#lib/home/learning.ts';
	import type { LandFile, LandPlace } from '#lib/land/file.ts';
	import { healthLine, type HealthReport } from '#lib/land/health.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import { assetRouteParams } from '#lib/mrn.ts';
	import { m } from '#lib/paraglide/messages.js';

	// What Marmot knows, drawn as a land under the ask box, or as a table where there is too little to walk between.
	interface Props {
		/** The one step that lets Marmot read what is wrong, for whoever may take it. */
		healthStep?: { label: string; href: string } | null;
		/** Whether anything is connected, so that there may soon be something to tell of. */
		connected?: boolean;
		/** While Marmot is being set up nothing else is asked for. */
		settingUp?: boolean;
		/** Marmot has done with what it was at, so the page has more to show. */
		onlearned?: () => void;
		/** Whether something waits that this person can settle, and nothing until that is known. */
		asking?: boolean;
	}
	let {
		healthStep = null,
		connected = false,
		settingUp = false,
		onlearned,
		asking = $bindable()
	}: Props = $props();

	const AGAIN = 2 * 60 * 1000;
	/** How soon the land is asked for again while it is still being made. */
	const SOON = 5 * 1000;

	type LandView = typeof import('#components/land/Land.svelte').default;

	let reader = new LandReader();
	let Land = $state.raw<LandView | null>(null);
	let whole = $state.raw<LandFile | null>(null);
	let newest = $state.raw<LandFile | null>(null);
	let showing = $state<'waiting' | 'land' | 'table' | 'too_many' | 'none'>('waiting');
	/** Things are being placed and there is no land to show yet. */
	let working = $state(false);
	let report = $state.raw<HealthReport | null>(null);
	const health = $derived.by(() => {
		const line = healthLine(report, !!whole?.reads.health);
		// That nothing is read is worth a line only where something can be done about it
		if (report?.state === 'not_read') return line && healthStep ? { line, step: healthStep } : null;
		return line ? { line, step: null } : null;
	});

	/** What the open answer names, and where it lies, which is asked once the answer is whole. */
	const named = $derived(
		assistant.open && !assistant.running ? namedLast(assistant.messages).join() : ''
	);
	let lying = $state.raw<Lying[]>([]);
	$effect(() => {
		const ids = showing === 'land' ? named : '';
		let gone = false;
		if (!ids) lying = [];
		else whereLie(ids.split(',')).then((things) => gone || (lying = things));
		return () => (gone = true);
	});

	const learning = new Learning(
		() => void again(),
		() => {
			onlearned?.();
			void again();
		}
	);
	const learned = $derived.by(() => {
		let now = learning.now;
		if (now?.would_help && settingUp) now = { ...now, would_help: undefined };
		return now && worthTelling(now) ? now : null;
	});
	let reading = $state(false);
	$effect(() => {
		if (learning.asked) asking = !!learned?.to_confirm.some((q) => q.may_confirm);
	});

	/** Where the things lie that Marmot is at now. Each answer of the server lets them stir once, and nothing stirs beside a lit answer. */
	let stirring = $state.raw<Lying[]>([]);
	const whereabouts = new Whereabouts();
	$effect(() => {
		if (!learning.beats || showing !== 'land') return;
		const at = (learning.now?.now ?? []).slice(0, 3).flatMap((n) => [n.id, n.with_id]);
		const ids = [...new Set(at.filter((id) => id !== undefined))];
		let gone = false;
		whereabouts.find(ids).then((things) => gone || (stirring = things));
		return () => (gone = true);
	});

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
			whereabouts.forget();
		} catch {
			whole = null;
		}
		working = reader.working && !(whole && worthDrawing(whole));
		if (reader.tooMany) showing = 'too_many';
		else if (!whole || whole.places.length === 0) showing = 'none';
		else if (!worthDrawing(whole)) showing = 'table';
		else {
			Land ??= (await import('#components/land/Land.svelte')).default;
			readHealth().then((r) => (report = r));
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
		if (inside || assistant.open) return;
		if (file && from === at) {
			if (file !== newest) whereabouts.forget();
			newest = file;
		}
		report = await readHealth();
	}

	onAccessChange(() => {
		reader = new LandReader();
		whereabouts.forget();
		start();
		learning.seen();
	});

	onMount(() => {
		// Nothing of it is asked for or loaded before the page itself stands
		let paint = requestAnimationFrame(() => {
			paint = requestAnimationFrame(() => {
				void start();
				learning.seen();
			});
		});
		return () => {
			cancelAnimationFrame(paint);
			learning.stop();
		};
	});
	$effect(() => {
		const every = setInterval(again, working ? SOON : AGAIN);
		return () => clearInterval(every);
	});
</script>

<svelte:document
	onvisibilitychange={() => {
		void again();
		learning.seen();
	}}
/>

<!-- Only a new phase is read out, not every name and number on the way -->
<p class="mm-visually-hidden" role="status">{learning.said}</p>

{#snippet top()}
	{#if learned}<WorkingOut {learned} onopen={() => (reading = true)} />{/if}
{/snippet}

{#if showing === 'land' && Land}
	<div
		role="presentation"
		onpointerenter={() => (inside = true)}
		onpointerleave={() => (inside = false)}
		onfocusin={() => (inside = true)}
		onfocusout={() => (inside = false)}
	>
		<Land {at} {load} file={newest} {link} {open} {health} {lying} {stirring} {top} />
	</div>
{:else if showing === 'table' && whole}
	<section aria-label={m.land_heading()}>
		<div class="row">{@render top()}</div>
		<PlaceTable file={whole} hrefOf={(p) => (p.open ? null : open(p))} />
		{#if !working}<p>{m.land_small()}</p>{/if}
	</section>
{:else if showing === 'too_many'}
	<div class="row">{@render top()}</div>
	<p>
		{m.land_too_many()}
		<mm-link href={resolve('/discover')}>{m.land_too_many_open()}</mm-link>
	</p>
{:else if showing === 'none' && (learned || connected)}
	<div class="row">{@render top()}</div>
{:else if showing === 'waiting'}
	<div class="room">{@render top()}</div>
{/if}

{#if reading && learned}
	<LearnedDrawer
		{learned}
		onsettled={(line) => learning.settle(line)}
		onclose={() => (reading = false)}
	/>
{/if}

<style>
	p {
		margin: var(--space-2) 0 0;
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	/* It keeps its height while there is nothing to say yet, so that nothing below moves when there is */
	.row {
		container-type: inline-size;
		min-block-size: var(--space-8);
	}
	.room {
		container-type: inline-size;
		block-size: min(clamp(21rem, 60vh, 41rem), 68cqi);
	}
</style>
