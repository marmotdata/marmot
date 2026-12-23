<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { opensRow } from '#lib/agents/rowClick.ts';
	import type { NeedsItem } from '#lib/agents/waiting.ts';
	import ShowMore from './ShowMore.svelte';

	// The changes waiting for approval, above everything else on an Agents page: the ones the viewer may approve first, then those that wait for someone else. Most urgent first and three at a time; See all opens the rest here. Each opens the change's own page, where it is decided.
	const SHOWN = 3;

	let {
		items,
		total = 0
	}: {
		items: NeedsItem[];
		/** How many wait for the viewer, where that may be more than items has. */
		total?: number;
	} = $props();

	let open = $state({ yours: false, others: false });
	let groups = $derived(
		(
			[
				{
					key: 'yours',
					heading: m.agents_needs_you_heading(),
					items: items.filter((i) => i.yours),
					total
				},
				{
					key: 'others',
					heading: m.agents_waiting_heading(),
					items: items.filter((i) => !i.yours),
					total: 0
				}
			] as const
		)
			.filter((g) => g.items.length)
			.map((g) => ({ ...g, total: Math.max(g.total, g.items.length) }))
	);
</script>

{#each groups as group (group.key)}
	<div class="needs">
		<mm-panel heading={group.heading} count={group.total} padding="none">
			<mm-list aria-label={group.heading}>
				{#each open[group.key] ? group.items : group.items.slice(0, SHOWN) as item (item.key)}
					<mm-list-item href={item.href} secondary={item.sub}>
						<mm-icon slot="start" name="rule" size={20} aria-hidden="true"></mm-icon>
						{item.what}
						{#if item.end}
							<mm-text slot="end" variant="dense" tone="secondary" numeric use:opensRow>
								{item.end}
							</mm-text>
						{/if}
					</mm-list-item>
				{/each}
			</mm-list>
		</mm-panel>
		{#if group.items.length > SHOWN}
			<ShowMore
				label={open[group.key]
					? m.agents_show_less()
					: m.agents_see_all({ formatted: String(group.total) })}
				expanded={open[group.key]}
				onclick={() => (open[group.key] = !open[group.key])}
			/>
		{/if}
		{#if open[group.key] && group.total > group.items.length}
			<mm-link href={resolve('/actions')}>
				{m.agents_needs_more({ count: group.total - group.items.length })}
			</mm-link>
		{/if}
	</div>
{/each}

<style>
	.needs {
		display: grid;
		gap: var(--space-2);
	}
</style>
