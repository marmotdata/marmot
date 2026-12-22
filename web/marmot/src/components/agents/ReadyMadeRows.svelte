<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { Blueprint } from '#lib/agents/blueprints.ts';
	import AgentLogos from './AgentLogos.svelte';

	// Ready-made agents as rows: the plugins each uses as small overlapping logos, the agent in one line, and a chevron that says "Review" on hover or focus. A row is one link or one button, so the whole row is the target. The page reads the whole sentence; the list reads the action alone.
	let {
		items,
		line,
		label,
		href,
		onpick
	}: {
		items: Blueprint[];
		line: 'sentence' | 'short';
		label: string;
		/** Where a row goes, on a page that links to New agent. */
		href?: (blueprint: Blueprint) => string;
		/** What a row does, where New agent is already open. */
		onpick?: (blueprint: Blueprint) => void;
	} = $props();
</script>

<mm-list aria-label={label}>
	{#each items as blueprint (blueprint.id)}
		<mm-list-item
			href={href?.(blueprint)}
			interactive={!href}
			onmm-activate={() => onpick?.(blueprint)}
		>
			<span slot="start"><AgentLogos providers={blueprint.uses} /></span>
			{blueprint[line]}
			<span slot="end" class="go" aria-hidden="true" use:opensRow>
				<span class="review">{m.agents_ready_made_review()}</span>
				<mm-icon name="chevron-right"></mm-icon>
			</span>
		</mm-list-item>
	{/each}
</mm-list>

<style>
	.go {
		display: inline-flex;
		align-items: center;
		gap: var(--space-1);
		color: var(--mm-text-3);
	}
	.review {
		color: var(--mm-text-2);
		font: var(--text-dense);
		opacity: 0;
	}
	mm-list-item:hover .review,
	mm-list-item:focus-within .review {
		opacity: 1;
	}
	mm-list-item:hover .go,
	mm-list-item:focus-within .go {
		color: var(--mm-text);
	}
	/* There is no hover on a touch screen, so the word would only take room */
	@media (hover: none) {
		.review {
			display: none;
		}
	}
	@media (prefers-reduced-motion: no-preference) {
		.review {
			transition: opacity 120ms;
		}
	}
</style>
