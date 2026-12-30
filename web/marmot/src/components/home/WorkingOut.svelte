<script lang="ts">
	import { doingNow, known, lastLearned, type Learned } from '#lib/home/learning.ts';

	// The one place on Home that shows what Marmot learns: what it is at now, what it knows in numbers, and behind it what it learned lately.
	let { learned, onopen }: { learned: Learned; onopen: () => void } = $props();

	const doing = $derived(doingNow(learned));
	const numbers = $derived(known(learned));
</script>

<div class="working">
	<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- a line of the map that can be pressed, like those of its key -->
	<button type="button" aria-haspopup="dialog" onclick={onopen}>
		{#if doing}<i aria-hidden="true"></i>{/if}
		<b class:quiet={!doing}>{doing || lastLearned(learned)}</b>
		{#if numbers.length}
			<span>
				{#each numbers as number (number)}<span>{number}</span>{/each}
			</span>
		{/if}
	</button>
</div>

<style>
	/* As high as the row it stands in, whatever it says, so that nothing below ever moves */
	.working {
		position: relative;
		block-size: var(--space-8);
		min-inline-size: 0;
	}
	button {
		display: flex;
		align-items: center;
		max-inline-size: 100%;
		min-block-size: var(--space-8);
		gap: var(--space-2);
		padding: 0;
		border: 0;
		background: none;
		color: var(--mm-text-2);
		font: var(--text-dense);
		text-align: start;
		white-space: nowrap;
		cursor: pointer;
	}
	b {
		overflow: hidden;
		min-inline-size: 0;
		color: var(--mm-text);
		font-weight: 500;
		text-overflow: ellipsis;
	}
	b.quiet {
		color: var(--mm-text-2);
		font-weight: 400;
	}
	button:hover b,
	button:focus-visible b {
		color: var(--mm-primary);
	}
	button > span {
		display: flex;
		flex: none;
		gap: var(--space-3);
		margin-inline-start: var(--space-3);
		font-variant-numeric: tabular-nums;
	}
	i {
		flex: none;
		inline-size: 0.5rem;
		block-size: 0.5rem;
		border-radius: 50%;
		background: var(--mm-primary);
	}
	@media (prefers-reduced-motion: no-preference) {
		i {
			animation: breathe 2.4s ease-in-out infinite;
		}
	}
	@keyframes breathe {
		50% {
			opacity: 0.3;
		}
	}
	/* The numbers go under the words there, over the free edge of the land */
	@container (max-width: 44rem) {
		button {
			flex-wrap: wrap;
			align-content: start;
			row-gap: 0;
			padding-block-start: var(--space-1);
		}
		b {
			flex: 1;
		}
		button > span {
			flex-basis: 100%;
			margin: 0;
			font: var(--text-caption);
		}
	}
</style>
