<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { opensRow } from '#lib/agents/rowClick.ts';
	import type { NeedsItem } from '#lib/agents/waiting.ts';
	import ShowMore from '#components/agents/ShowMore.svelte';
	import ChangeView from './ChangeView.svelte';

	// The changes waiting for approval, on every page that lists them: the ones the viewer may approve first, then those that wait for someone else. Most urgent first and three at a time. The first of theirs is open to be decided here, and any other opens in its place.
	const SHOWN = 3;

	let {
		items,
		total = 0,
		ondecided
	}: {
		items: NeedsItem[];
		/** How many wait for the viewer, where that may be more than items has. */
		total?: number;
		ondecided?: () => void;
	} = $props();

	let all = $state({ yours: false, others: false });
	let chosen = $state<NeedsItem | null>(null);
	/** One decided here stays with what became of it, though it waits no longer, until another is opened. */
	let decided = $state<NeedsItem | null>(null);
	let current = $derived(
		decided ?? items.find((i) => i.id === chosen?.id) ?? items.find((i) => i.yours) ?? null
	);
	let listed = $derived(
		decided && !items.some((i) => i.id === decided?.id) ? [decided, ...items] : items
	);
	let groups = $derived(
		(
			[
				{ key: 'yours', heading: m.changes_state_yours(), yours: true, total },
				{ key: 'others', heading: m.changes_state_others(), yours: false, total: 0 }
			] as const
		)
			.map((g) => {
				const own = listed.filter((i) => i.yours === g.yours);
				const waiting = items.filter((i) => i.yours === g.yours).length;
				// Never hides just one
				const few = own.length <= SHOWN + 1;
				return { ...g, items: own, few, total: Math.max(g.total, waiting) };
			})
			.filter((g) => g.items.length)
	);

	function open(item: NeedsItem) {
		decided = null;
		chosen = item;
	}
</script>

{#each groups as group (group.key)}
	<div class="needs">
		<mm-section
			level={2}
			heading={group.total ? `${group.heading} (${group.total})` : group.heading}
		>
			<div class="needs">
				{#each all[group.key] || group.few ? group.items : group.items.slice(0, SHOWN) as item (item.id)}
					{#if item.id === current?.id}
						<ChangeView
							id={item.id}
							inList
							ondecided={() => {
								decided = item;
								ondecided?.();
							}}
						/>
					{:else}
						<mm-panel padding="none">
							<mm-list aria-label={item.what}>
								<mm-list-item interactive secondary={item.sub} onmm-activate={() => open(item)}>
									{item.what}
									{#if item.end}
										<mm-text slot="end" variant="dense" tone="secondary" numeric use:opensRow>
											{item.end}
										</mm-text>
									{/if}
								</mm-list-item>
							</mm-list>
						</mm-panel>
					{/if}
				{/each}
			</div>
		</mm-section>
		{#if !group.few}
			<ShowMore
				label={all[group.key]
					? m.agents_show_less()
					: m.agents_see_all({ formatted: String(group.total) })}
				expanded={all[group.key]}
				onclick={() => (all[group.key] = !all[group.key])}
			/>
		{/if}
		{#if all[group.key] && group.total > group.items.length}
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
