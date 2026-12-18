<script lang="ts">
	import '@marmotdata/elements/tile.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { RegistryEntry } from '#lib/plugins/community.ts';
	import TierBadge from './TierBadge.svelte';

	// The plugin registry's community plugins as cards, most popular first, with search. A plugin the operator's allowlist leaves out is shown with a label and cannot be opened for install, never hidden.
	let {
		entries,
		notAllowed,
		installed,
		canManage,
		onReview
	}: {
		entries: RegistryEntry[];
		notAllowed: string[];
		/** IDs of the plugins already approved here. */
		installed: string[];
		canManage: boolean;
		onReview: (id: string) => void;
	} = $props();

	let search = $state('');

	const idOf = (e: RegistryEntry) => `${e.namespace}/${e.name}`.toLowerCase();

	let shown = $derived.by(() => {
		const q = search.trim().toLowerCase();
		return entries
			.filter(
				(e) =>
					!q ||
					idOf(e).includes(q) ||
					(e.display_name ?? '').toLowerCase().includes(q) ||
					(e.description ?? '').toLowerCase().includes(q)
			)
			.sort((a, b) => (b.rank ?? 0) - (a.rank ?? 0) || idOf(a).localeCompare(idOf(b)));
	});
</script>

<div class="mm-stack" style="--mm-gap: var(--space-4)">
	<mm-search-field
		label={m.community_browse_search()}
		hide-label
		placeholder={m.community_browse_search()}
		value={search}
		style="inline-size: min(22rem, 100%)"
		oninput={(e: Event) => (search = (e.currentTarget as HTMLInputElement).value)}
	></mm-search-field>
	{#if !canManage}
		<mm-text block variant="caption" tone="secondary">{m.community_ask_admin()}</mm-text>
	{/if}
	{#if shown.length === 0}
		<mm-empty-state
			compact
			heading={entries.length === 0
				? m.community_browse_empty_heading()
				: m.community_browse_no_match_heading()}
			description={entries.length === 0
				? m.community_browse_empty_body()
				: m.community_browse_no_match_body()}
		></mm-empty-state>
	{:else}
		<div class="grid" role="list" aria-label={m.community_browse_label()}>
			{#each shown as e (idOf(e))}
				{@const id = idOf(e)}
				{@const excluded = notAllowed.includes(id)}
				<div role="listitem">
					<mm-tile
						icon="extension"
						description={e.description ?? ''}
						disabled={excluded || !canManage}
						data-testid="community-card"
						data-plugin={id}
						onclick={() => onReview(id)}
					>
						{e.display_name || e.name}
						<span slot="meta" class="mm-cluster" style="--mm-gap: var(--space-2)">
							<TierBadge tier={e.tier} />
							<span class="mm-mono mm-caption">{id}</span>
							{#if installed.includes(id)}
								<mm-tag>{m.community_browse_installed()}</mm-tag>
							{/if}
							{#if excluded}
								<mm-text variant="caption" tone="secondary">{m.community_not_allowed()}</mm-text>
							{/if}
						</span>
					</mm-tile>
				</div>
			{/each}
		</div>
	{/if}
</div>

<style>
	.grid {
		display: grid;
		gap: var(--space-3);
		grid-template-columns: repeat(auto-fill, minmax(18rem, 1fr));
	}
</style>
