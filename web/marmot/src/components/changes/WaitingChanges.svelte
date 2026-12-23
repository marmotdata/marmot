<script lang="ts">
	import { untrack } from 'svelte';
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
	/** The one that is open. It stays, with what became of it, until the viewer opens another: whoever is about to press Approve must never find a different change under the pointer. */
	let current = $state<{ item: NeedsItem; at: number } | null>(null);
	let opened = $state('');

	const placeOf = (item: NeedsItem) =>
		items.filter((i) => i.yours === item.yours).findIndex((i) => i.id === item.id);

	$effect.pre(() => {
		const id = untrack(() => current?.item.id);
		const yours = untrack(() => current?.item.yours);
		const item = items.find((i) => (id ? i.id === id && i.yours === yours : i.yours));
		// Its place stays too, so a row that goes or comes above it does not move it under the pointer
		if (item) current = { item, at: untrack(() => current?.at) ?? placeOf(item) };
	});
	let groups = $derived(
		(
			[
				{ key: 'yours', heading: m.changes_state_yours(), yours: true, total },
				{ key: 'others', heading: m.changes_state_others(), yours: false, total: 0 }
			] as const
		)
			.map((g) => {
				const own = items.filter((i) => i.yours === g.yours && i.id !== current?.item.id);
				// Where it was, so nothing jumps when it no longer waits or waits longer than the rest
				if (current?.item.yours === g.yours) own.splice(current.at, 0, current.item);
				const waiting = items.filter((i) => i.yours === g.yours).length;
				// Never hides just one
				const few = own.length <= SHOWN + 1;
				const rows =
					all[g.key] || few ? own : own.filter((i, n) => n < SHOWN || i.id === current?.item.id);
				return { ...g, held: own.length, rows, few, total: Math.max(g.total, waiting) };
			})
			.filter((g) => g.held)
	);

	function open(item: NeedsItem) {
		current = { item, at: placeOf(item) };
		opened = item.id;
	}
</script>

{#each groups as group (group.key)}
	<div class="needs">
		<mm-section
			level={2}
			heading={group.total ? `${group.heading} (${group.total})` : group.heading}
		>
			<div class="needs">
				{#each group.rows as item, n (item.id)}
					{#if item.id === current?.item.id}
						<ChangeView
							id={item.id}
							inList
							opened={opened === item.id}
							above={group.rows
								.slice(0, n)
								.map((i) => i.id)
								.join()}
							{ondecided}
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
		{#if all[group.key] && group.total > group.held}
			<mm-link href={resolve('/actions')}>
				{m.agents_needs_more({ count: group.total - group.held })}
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
