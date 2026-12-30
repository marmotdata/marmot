<script lang="ts">
	import { renderReply } from '#lib/assistant/render.ts';
	import { blocksOf, sourcesOf } from '#lib/pages/figures.ts';
	import type { PagePart } from '#lib/pages/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatDateTime, formatList } from '#lib/utils/format.ts';
	import PageResults from './PageResults.svelte';

	// What a page says and shows, the same for its owner and for everyone else who may see it. onedit, given to someone who may edit it, brings back words that are hidden.
	let { parts, onedit }: { parts: PagePart[]; onedit?: () => void } = $props();

	const blocks = $derived(blocksOf(parts));
	const sources = $derived(sourcesOf(parts));
</script>

{#each blocks as block (block.at)}
	{#if block.kind !== 'words'}
		<PageResults {block} named={sources.length > 1} />
	{:else if block.part.hidden}
		<p class="hidden">
			<mm-text variant="dense" tone="secondary">{m.pages_words_hidden()}</mm-text>
			{#if onedit}
				<mm-button size="sm" variant="text" onclick={onedit}>{m.pages_edit_text()}</mm-button>
			{/if}
		</p>
	{:else}
		<div class="words">
			<!-- eslint-disable-next-line svelte/no-at-html-tags -- rendered by renderReply: raw HTML escaped, no images, only links that resolve to this origin -->
			<div class="mm-prose">{@html renderReply(block.part.text ?? '')}</div>
			{#if block.part.stale?.length}
				<mm-text variant="caption" tone="secondary" block>
					{m.pages_words_unheld({
						count: block.part.stale.length,
						figures: formatList(block.part.stale)
					})}
				</mm-text>
			{/if}
			{#if block.part.written_for}
				<mm-text variant="caption" tone="secondary" block>
					{m.pages_words_from({ when: formatDateTime(block.part.written_for) })}
				</mm-text>
			{/if}
		</div>
	{/if}
{/each}

<style>
	.words {
		display: grid;
		gap: var(--space-2);
		max-inline-size: 44rem;
		text-wrap: pretty;
	}
	.hidden {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
		margin: 0;
	}
	/* The app's reset takes the markers off every list */
	.mm-prose :global(ul) {
		list-style: disc;
	}
	.mm-prose :global(ol) {
		list-style: decimal;
	}
</style>
