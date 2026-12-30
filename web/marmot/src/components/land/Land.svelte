<script lang="ts">
	import { typeIcon } from '@marmotdata/icons';
	import { onMount, tick, untrack, type Snippet } from 'svelte';
	import PlaceTable from './PlaceTable.svelte';
	import { inside, type LandFile, type LandPlace } from '#lib/land/file.ts';
	import { lightOn, spotOf, type Lying } from '#lib/land/answer.ts';
	import { Scene, type Lens, type Lit } from '#lib/land/scene.ts';
	import { readPlace, sayLevel, sayPlace, unknownIn } from '#lib/land/words.ts';
	import { theme } from '#lib/stores/theme.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber, truncate } from '#lib/utils/format.ts';

	let {
		at = '',
		load,
		file = null,
		link,
		open,
		lying = [],
		health = null,
		stirring = [],
		top,
		still = false
	}: {
		/** The level to show: '' for the whole, else ids joined by '/'. */
		at?: string;
		load: (at: string) => Promise<LandFile | null>;
		/** The newest file of this level, when it changed. */
		file?: LandFile | null;
		/** The page of a level. */
		link: (at: string) => string;
		/** The page of a single thing, or none. */
		open: (place: LandPlace) => string | null;
		/** Where the things an answer names lie, to be lit while the rest is quiet. */
		lying?: Lying[];
		/** What the key says of health, and the one step that lets Marmot read it. */
		health?: { line: string; step?: { label: string; href: string } | null } | null;
		/** Where something happens now. Each new list lets those places stir once. */
		stirring?: Lying[];
		/** Stands in the free room of the header, over the land. */
		top?: Snippet;
		still?: boolean;
	} = $props();

	/** At most this many names stand by themselves. The others wait until their place is pointed at. */
	const NAMES = 14;
	const NAMES_NARROW = 8;
	const LONGEST = 30;

	let stage: HTMLElement;
	let ends: HTMLElement;
	let trail: HTMLElement;
	let upper = $state<HTMLElement>();
	let scene: Scene | null = null;
	let shown = $state.raw<LandFile | null>(null);
	let over = $state<string | null>(null);
	let lit = $state.raw<Lit | null>(null);
	let lens = $state<Lens>(null);
	let list = $state(false);
	let narrow = $state(false);
	let moving = $state(false);
	/** Touched once, which only tells. A second touch goes in. */
	let held = $state<string | null>(null);
	let touched = false;
	let byKey = false;

	const pointed = $derived(shown?.places.find((p) => p.id === over) ?? null);
	const said = $derived(shown ? (pointed ? sayPlace(shown, pointed) : sayLevel(shown)) : []);
	const unknown = $derived(shown && unknownIn(shown));

	/** The largest places first. Among single things one of each type, so that their names tell what lies here. */
	const names = $derived.by(() => {
		if (!shown) return [];
		const by = [...shown.places].sort(
			(a, b) => b.r + (b.height ?? 0) * 0.3 - a.r - (a.height ?? 0) * 0.3
		);
		const single = by.every((p) => p.count.things === 1);
		const first = by.filter((p, i) => single && by.findIndex((q) => q.type === p.type) === i);
		return by.map((place, i) => ({
			place,
			rank: single ? i - (first.includes(place) ? 20 : 0) : i,
			waits: !single && i >= (narrow ? NAMES_NARROW : NAMES),
			big: i < (narrow ? 2 : 3),
			twin: by.some((q) => q !== place && q.name === place.name)
		}));
	});
	const exits = $derived(lit?.exits.slice(0, narrow ? 3 : 5) ?? []);
	/** Only the largest counts are written beside their names. */
	const counts = $derived(
		new Map([...(lit?.places ?? [])].sort((a, b) => b[1] - a[1]).slice(0, 5))
	);

	const hrefOf = (place: LandPlace): string | null =>
		place.open ? link(inside(at, place.id)) : open(place);

	const lenses = $derived.by(() => {
		if (!shown) return [];
		const { wrong, new: fresh } = shown.count;
		return [
			{ id: 'wrong' as const, label: m.land_key_wrong(), count: wrong },
			{ id: 'new' as const, label: m.land_key_new(), count: fresh },
			{ id: 'mist' as const, label: m.land_key_unknown(), count: unknown }
		].filter((l) => l.count);
	});

	onMount(() => {
		const on = {
			async onground(ground: { file: LandFile }) {
				shown = ground.file;
				narrow = stage.clientWidth < 700;
				moving = false;
				await tick();
				scene?.names();
			},
			onpoint: (id: string | null) => (over = id),
			async onlit(now: Lit | null) {
				lit = now;
				await tick();
				scene?.names();
			}
		};
		scene = new Scene(stage, on, {
			source: load,
			still,
			taken: () => [...trail.children, ...ends.children, ...(upper?.children ?? [])]
		});
		begin(at);
		return () => {
			scene?.destroy();
			scene = null;
		};
	});

	$effect(() => {
		const to = at;
		untrack(() => go(to));
	});
	$effect(() => {
		if (file) scene?.change(file);
	});
	$effect(() => {
		void $theme;
		scene?.recolour();
	});
	$effect(() => scene?.lens(lens));
	$effect(() => {
		// It lights again whenever another level stands
		const now = shown && lightOn(shown, lying);
		untrack(() => (now ? scene?.light(now, true) : lit && scene?.light(null)));
	});

	$effect(() => {
		const now = stirring;
		untrack(() => shown && scene?.stir(now.flatMap((thing) => spotOf(shown!, thing) ?? [])));
	});

	let stands = false;
	let beginning: string | null = null;
	async function begin(to: string) {
		// Mounting and the first look at the address both ask. A second start of the same level would put out what an answer lit
		if (beginning === to) return;
		beginning = to;
		if (await scene?.start(to)) stands = true;
		if (beginning === to) beginning = null;
	}

	async function go(to: string) {
		if (!scene) return;
		if (!stands) return begin(to);
		if (scene.at === to) return;
		const from = scene.at;
		held = null;
		moving = true;
		const there = await scene.travel(to);
		moving = false;
		if (!there || !byKey) return;
		// By keyboard one stands at a name again: the place one came out of, or the first
		byKey = false;
		await tick();
		const id = from.slice(to ? to.length + 1 : 0).split('/')[0];
		(tag(id) ?? stage.querySelector<HTMLElement>('[data-at]'))?.focus({ preventScroll: true });
	}

	const tag = (id: string) => stage.querySelector<HTMLElement>(`[data-at="${CSS.escape(id)}"]`);

	/** Goes on only at the second touch, as a finger can't point first. */
	function press(e: MouseEvent, id: string | null): void {
		byKey = e.detail === 0;
		if (!touched || byKey) return;
		if (id && held === id) return;
		e.preventDefault();
		held = id;
		if (id) scene?.point(id, true);
		else scene?.release();
	}

	function pressGround(e: MouseEvent): void {
		if ((e.target as Element).closest('a')) return;
		const id = scene?.pointer(e) ?? null;
		press(e, id);
		if (!id || e.defaultPrevented) return;
		tag(id)?.click();
	}

	function move(e: PointerEvent): void {
		touched = e.pointerType !== 'mouse';
		if (touched) return;
		const under = scene?.pointer(e) ?? null;
		const named = (e.target as Element).closest<HTMLElement>('[data-at]');
		scene?.point(named?.dataset.at ?? under);
	}

	function leave(): void {
		if (touched) return;
		scene?.pointer(null);
		scene?.point(null);
	}

	const ARROWS: Record<string, [number, number]> = {
		ArrowLeft: [-1, 0],
		ArrowRight: [1, 0],
		ArrowUp: [0, -1],
		ArrowDown: [0, 1]
	};
	function arrow(e: KeyboardEvent, id: string): void {
		const way = ARROWS[e.key];
		const to = way && scene?.beside(id, ...way);
		if (!way) return;
		e.preventDefault();
		if (to) tag(to)?.focus();
	}

	function focused(e: FocusEvent, id: string): void {
		if ((e.currentTarget as Element).matches(':focus-visible')) scene?.point(id);
	}

	async function toggleList() {
		list = !list;
		await tick();
		if (!list) scene?.names();
	}
</script>

<section class="land" aria-label={m.land_heading()} aria-busy={!shown}>
	<header>
		<div class="trail" class:free={(shown?.trail.length ?? 0) < 2} bind:this={trail}>
			{#each shown?.trail ?? [] as step, i (step.id)}
				{@const path = shown!.trail
					.slice(1, i + 1)
					.map((t) => t.id)
					.join('/')}
				{@const name = i ? step.name : m.land_everything()}
				{#if i < shown!.trail.length - 1}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved by link() -->
					<a
						href={link(path)}
						data-sveltekit-reset="false"
						onclick={(e) => (byKey = e.detail === 0)}
					>
						{#if i === shown!.trail.length - 2}<mm-icon name="arrow-back"></mm-icon>{/if}
						{name}
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{:else if i}
					<h2>{name}</h2>
				{/if}
			{/each}
		</div>
		{#if top}
			<div class="top" class:within={(shown?.trail.length ?? 0) > 1} bind:this={upper}>
				{@render top()}
			</div>
		{/if}
		<div class="ends" bind:this={ends}>
			<mm-button
				size="sm"
				variant="ghost"
				icon={list ? 'layers' : 'table-rows'}
				onclick={toggleList}
			>
				{list ? m.land_list_back() : m.land_list()}
			</mm-button>
		</div>
	</header>

	{#if list && shown}
		<div class="list">
			<PlaceTable file={shown} {hrefOf} />
		</div>
	{/if}

	<!-- Every place is a link in the list of names below. This only lets a pointer reach the ground under them -->
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div
		class="stage"
		class:away={list}
		bind:this={stage}
		onpointerdown={(e) => (touched = e.pointerType !== 'mouse')}
		onpointermove={move}
		onpointerleave={leave}
		onclick={pressGround}
	>
		<ul class="names" class:moving aria-label={m.land_names()}>
			{#each names as { place, rank, waits, big, twin } (place.id)}
				{@const href = hrefOf(place)}
				{@const many = counts.get(place.id)}
				<li>
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved by link() and open() -->
					<a
						{href}
						role={href ? undefined : 'link'}
						tabindex={href ? undefined : 0}
						aria-disabled={href ? undefined : 'true'}
						class:big
						class:on={over === place.id}
						class:lit={lit?.places.has(place.id)}
						class:dim={!!lit?.places.size && lit.from !== place.id && !lit.places.has(place.id)}
						class:sourced={!!place.named_by && place.named_by !== 'person'}
						data-at={place.id}
						data-rank={over === place.id ? -99 : rank}
						data-waits={waits && over !== place.id ? '' : undefined}
						data-sveltekit-reset="false"
						aria-label={readPlace(shown!, place)}
						onclick={(e) => press(e, place.id)}
						onfocus={(e) => focused(e, place.id)}
						onblur={() => scene?.point(null)}
						onkeydown={(e) => arrow(e, place.id)}
					>
						{#if place.type}<mm-icon name={typeIcon(place.type)}></mm-icon>{/if}
						<b>{truncate(place.name, LONGEST)}</b>
						{#if twin && place.type}<i>{place.type}</i>{/if}
						{#if many}<i>{formatNumber(many)}</i>{/if}
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</li>
			{/each}
		</ul>
		<div class="exits" aria-hidden="true">
			{#each exits as exit, i (exit.name)}
				<span data-exit={i}>{exit.name} <i>{formatNumber(exit.things)}</i></span>
			{/each}
		</div>
	</div>

	<div class="below" class:away={list}>
		<p class="tell">
			{#each said as piece, i (i)}{#if piece.bold}<b>{piece.text}</b>{:else if piece.bad}<strong>
						{piece.text}
					</strong>{:else}{piece.text}{/if}{/each}
			{#if held && pointed && hrefOf(pointed)}
				<mm-button size="sm" href={hrefOf(pointed)}>
					{pointed.open ? m.land_go_in() : m.land_open_thing()}
				</mm-button>
			{/if}
		</p>
		{#if shown}
			<div class="keys">
				{#each lenses as l (l.id)}
					<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- a line of the key that can be pressed, not a button of its own -->
					<button
						type="button"
						class={l.id}
						aria-pressed={lens === l.id}
						onclick={() => (lens = lens === l.id ? null : l.id)}
					>
						<i></i><b>{formatNumber(l.count ?? 0)}</b>
						{l.label}
					</button>
				{/each}
				{#if shown.reads.need}
					<span class="height"><i></i>{m.land_key_height()}</span>
				{:else}
					<span>{m.land_key_no_need()}</span>
				{/if}
				{#if health}
					<span>
						{health.line}
						{#if health.step}<mm-link href={health.step.href}>{health.step.label}</mm-link>{/if}
					</span>
				{/if}
				{#if shown.rest}
					<span>
						{m.land_more({ count: shown.rest, formatted: formatNumber(shown.rest) })}
					</span>
				{/if}
			</div>
		{/if}
	</div>
</section>

<style>
	.land {
		position: relative;
		container-type: inline-size;
	}
	header {
		position: relative;
		z-index: 2;
		/* The same whatever stands in it, so that the land never moves */
		min-block-size: var(--space-8);
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
		pointer-events: none;
	}
	.trail {
		display: flex;
		align-items: center;
		min-inline-size: 0;
		gap: var(--space-2);
		font: var(--text-label);
		white-space: nowrap;
	}
	.ends {
		margin-inline-start: auto;
	}
	.top {
		flex: 1;
		min-inline-size: 0;
	}
	/* Nothing leads back from the whole, so its room is for what stands beside it */
	.trail.free {
		display: none;
	}
	.trail > *,
	.top > :global(*),
	.ends > * {
		pointer-events: auto;
	}
	.trail h2 {
		margin: 0;
		overflow: hidden;
		font: inherit;
		text-overflow: ellipsis;
	}
	.trail a {
		display: inline-flex;
		align-items: center;
		gap: var(--space-1);
		color: var(--mm-text-2);
		text-decoration: none;
	}
	.trail a::after {
		content: '/';
		color: var(--mm-text-3);
		margin-inline-start: var(--space-1);
	}
	.trail a:hover {
		color: var(--mm-primary);
	}
	.stage {
		position: relative;
		/* The land runs out over the page's gutters, up under the header and down to its sentence */
		margin-block: calc(-1 * var(--space-8)) 0;
		margin-inline: calc(-1 * var(--space-6));
		block-size: min(clamp(21rem, 60vh, 41rem), 68cqi);
		overflow: hidden;
		touch-action: pan-y;
	}
	.stage :global(canvas) {
		position: absolute;
		inset: 0;
		inline-size: 100%;
		block-size: 100%;
	}
	.away {
		display: none;
	}
	.names,
	.exits {
		position: absolute;
		inset: 0;
		margin: 0;
		padding: 0;
		list-style: none;
		pointer-events: none;
		transition: opacity var(--duration-fast);
	}
	.names.moving {
		opacity: 0;
	}
	.names a,
	.exits span {
		position: absolute;
		inset: 0 auto auto 0;
		color: var(--mm-text);
		font: var(--text-label);
		white-space: nowrap;
		text-decoration: none;
		pointer-events: auto;
		/* Paper round the letters, so that they read over any ground */
		text-shadow:
			0 0 2px var(--mm-paper),
			0 0 3px var(--mm-paper),
			0 0 4px var(--mm-paper),
			0 0 6px var(--mm-paper),
			0 0 9px var(--mm-paper),
			0 0 14px var(--mm-paper);
		transition: opacity var(--duration-fast);
	}
	.names b {
		font-weight: 600;
	}
	.names .sourced b {
		font-weight: 500;
	}
	.names .big {
		font: var(--text-body-strong);
	}
	.names i,
	.exits i {
		margin-inline-start: var(--space-1);
		color: var(--mm-text-2);
		font-style: normal;
		font-weight: 400;
		font-variant-numeric: tabular-nums;
	}
	.names a::before {
		content: '';
		position: absolute;
		inset-block-start: 100%;
		inset-inline-start: var(--foot, 50%);
		inline-size: 1px;
		block-size: var(--stem, 0);
		background: var(--mm-text-3);
		opacity: 0.6;
	}
	.names :global(a[data-out]) {
		opacity: 0;
		pointer-events: none;
	}
	.names a.dim {
		opacity: 0.34;
	}
	.names :global(a.dim[data-out]) {
		opacity: 0;
	}
	.names a.on,
	.names a:focus-visible {
		opacity: 1;
		color: var(--mm-primary);
	}
	.names .lit i,
	.exits span {
		color: var(--mm-primary);
		font-weight: 600;
	}
	.names mm-icon {
		--mm-icon-size: 1em;
		vertical-align: -0.15em;
		color: var(--mm-text-2);
	}
	.tell {
		margin: 0;
		min-block-size: 1.6em;
		color: var(--mm-text-2);
		font: var(--text-body-lg);
		text-wrap: pretty;
	}
	.tell b {
		color: var(--mm-text);
		font-weight: 600;
	}
	.tell strong {
		color: var(--mm-danger);
		font-weight: 600;
	}
	.keys {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-1) var(--space-6);
		margin-block-start: var(--space-2);
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.keys > * {
		display: inline-flex;
		align-items: center;
		gap: var(--space-1);
		min-block-size: var(--space-8);
	}
	.keys button {
		padding: 0;
		border: 0;
		background: none;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}
	.keys b {
		color: var(--mm-text);
		font-weight: 600;
		font-variant-numeric: tabular-nums;
	}
	.keys button:hover,
	.keys [aria-pressed='true'] {
		color: var(--mm-text);
	}
	.keys [aria-pressed='true'] {
		text-decoration: underline;
		text-decoration-color: var(--mm-primary);
		text-decoration-thickness: 2px;
		text-underline-offset: 0.4em;
	}
	.keys i {
		inline-size: 0.6rem;
		block-size: 0.6rem;
		margin-inline-end: var(--space-1);
		border-radius: 50%;
	}
	.keys .wrong i {
		background: var(--mm-danger);
	}
	.keys .new i {
		background: var(--mm-warning);
	}
	.keys .mist i {
		inline-size: 1.25rem;
		background: radial-gradient(closest-side, var(--mm-text-3), transparent);
	}
	.keys .height i {
		inline-size: 0.9rem;
		border-radius: 0;
		background: var(--mm-contour-index);
		clip-path: polygon(0 100%, 50% 0, 100% 100%);
	}
	.list {
		margin-block: var(--space-3) var(--space-4);
	}
	@container (max-width: 44rem) {
		.stage {
			block-size: clamp(20rem, 46vh, 26rem);
		}
		.tell {
			/* Three lines, so that a longer sentence doesn't push the page down */
			min-block-size: 4.8em;
		}
		/* The way back needs the room */
		.top.within {
			display: none;
		}
		.keys {
			column-gap: var(--space-4);
		}
	}
</style>
