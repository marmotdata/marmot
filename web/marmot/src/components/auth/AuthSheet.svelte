<script lang="ts">
	import type { Snippet } from 'svelte';

	// The sign-in page's sheet: the brand panel beside a narrow column for the form, stacked on small screens and in sign-in windows
	let { children }: { children: Snippet } = $props();
</script>

<div class="sheet">
	<section class="brand" aria-label="Marmot">
		<mm-topography seed={5} fade="end"></mm-topography>
		<mm-logo size={36} clear-space></mm-logo>
	</section>

	<main class="side">
		<div class="mm-stack form">
			{@render children()}
		</div>
	</main>
</div>

<style>
	.sheet {
		min-height: 100vh;
		background: var(--mm-paper);
		color: var(--mm-text);
		display: grid;
		grid-template-columns: minmax(0, 5fr) minmax(0, 4fr);
	}
	.brand {
		position: relative;
		isolation: isolate;
		overflow: hidden;
		display: flex;
		flex-direction: column;
		justify-content: space-between;
		gap: var(--space-6);
		padding: var(--space-8);
		background: var(--mm-sunken);
		border-inline-end: 1px solid var(--mm-rule);
	}
	.side {
		display: grid;
		align-items: center;
		justify-items: start;
		padding: var(--space-8) var(--space-12);
	}
	.form {
		--mm-gap: var(--space-5);
		inline-size: min(100%, 24rem);
	}
	@media (max-width: 768px) {
		.sheet {
			grid-template-columns: minmax(0, 1fr);
			grid-template-rows: auto 1fr;
		}
		.brand {
			min-height: 220px;
			padding: var(--space-5) var(--space-4);
			border-inline-end: 0;
			border-block-end: 1px solid var(--mm-rule);
		}
		.side {
			align-items: start;
			padding: var(--space-6) var(--space-4) var(--space-8);
		}
	}
</style>
