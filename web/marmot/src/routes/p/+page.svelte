<script lang="ts">
	import { onMount } from 'svelte';
	import { openLink, PageError, type OutsidePage } from '#lib/pages/api.ts';
	import { readOn } from '#lib/pages/figures.ts';
	import { m } from '#lib/paraglide/messages.js';
	import PageBrand from '#components/pages/PageBrand.svelte';
	import PageBody from '#components/pages/PageBody.svelte';

	// A page as someone outside Marmot sees it, opened by what the link holds after its #. Nothing else of Marmot is on it.
	let shown = $state<OutsidePage | null>(null);
	let failed = $state<PageError | null>(null);

	onMount(load);

	async function load() {
		shown = failed = null;
		try {
			shown = await openLink(location.hash.slice(1));
		} catch (err) {
			failed = err instanceof PageError ? err : new PageError('failed');
		}
	}
</script>

<svelte:head>
	<title>{shown?.title ?? m.pages_one()}</title>
	<meta name="robots" content="noindex, nofollow" />
	<meta name="referrer" content="no-referrer" />
</svelte:head>

<svelte:window onhashchange={load} />

<main>
	{#if failed}
		<mm-empty-state
			heading={failed.code === 'not_found' ? m.pages_link_none() : m.pages_load_error()}
			description={failed.code === 'not_found'
				? m.pages_link_none_body()
				: failed.code === 'too_often'
					? m.pages_link_too_often()
					: failed.message}
			seed={9}
		>
			{#if failed.code !== 'not_found'}
				<mm-button slot="action" onclick={load}>{m.common_retry()}</mm-button>
			{/if}
		</mm-empty-state>
	{:else if !shown}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else}
		<PageBrand brand={shown.brand}>
			<mm-page-header
				heading={shown.title}
				caption={`${m.pages_shared_by({ name: shown.owner })} · ${m.pages_read({ when: readOn(shown.taken_at) })}`}
			></mm-page-header>
			<PageBody parts={shown.parts} />
		</PageBrand>
	{/if}
	<footer>
		<mm-text variant="caption" tone="secondary">
			<a href="https://marmotdata.io" rel="noopener noreferrer">{m.pages_made_with()}</a>
		</mm-text>
	</footer>
</main>

<style>
	main {
		display: flex;
		flex-direction: column;
		gap: var(--space-12);
		box-sizing: border-box;
		max-inline-size: calc(56rem + 2 * var(--space-6));
		min-block-size: 100dvh;
		margin-inline: auto;
		padding: var(--space-12) var(--space-6) var(--space-6);
	}
	footer {
		margin-block-start: auto;
		border-block-start: 1px solid var(--mm-rule);
		padding-block-start: var(--space-3);
	}
	footer a {
		color: inherit;
	}
	@media (max-width: 640px) {
		main {
			padding: var(--space-6) var(--space-4) var(--space-4);
		}
	}
</style>
