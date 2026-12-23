<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { opensRow } from '#lib/agents/rowClick.ts';
	import type { NeedsItem } from '#lib/agents/waiting.ts';
	import ShowMore from './ShowMore.svelte';

	// The changes waiting for approval, above everything else on an Agents page, most urgent first. Three at a time; See all opens the rest here. Each opens the change's own page, where it is decided.
	const SHOWN = 3;

	let { items }: { items: NeedsItem[] } = $props();

	let open = $state(false);
	let shown = $derived(open ? items : items.slice(0, SHOWN));
</script>

{#if items.length}
	<div class="needs">
		<mm-panel heading={m.agents_needs_you_heading()} count={items.length} padding="none">
			<mm-list aria-label={m.agents_needs_you_label()}>
				{#each shown as item (item.key)}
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
		{#if items.length > SHOWN}
			<ShowMore
				label={open ? m.agents_show_less() : m.agents_see_all({ formatted: String(items.length) })}
				expanded={open}
				onclick={() => (open = !open)}
			/>
		{/if}
	</div>
{/if}

<style>
	.needs {
		display: grid;
		gap: var(--space-2);
	}
</style>
