<script lang="ts">
	import { PROVIDER_ICON_FALLBACK, hasProviderMark } from '@marmotdata/icons';
	import { CATALOGUE } from '#lib/agents/blueprints.ts';

	// The plugins an agent or change uses as small round logos, each over the one before it with a ring in the surface colour so it reads as cut out. The catalogue has no logo of its own, so it shows its icon, and a plugin with no mark, such as a private one, shows the generic plugin icon.
	let { providers, align = true }: { providers: string[]; align?: boolean } = $props();
</script>

<span class="logos" class:align aria-hidden="true">
	{#each providers as plugin (plugin)}
		<span class="logo">
			{#if plugin === CATALOGUE}
				<mm-icon name="menu-book"></mm-icon>
			{:else if !hasProviderMark(plugin)}
				<mm-icon name={PROVIDER_ICON_FALLBACK}></mm-icon>
			{:else}
				<mm-provider-logo provider={plugin} size="16" decorative></mm-provider-logo>
			{/if}
		</span>
	{/each}
</span>

<style>
	.logos {
		display: inline-flex;
		align-items: center;
	}
	/* Room for three logos with their overlap, so text after them lines up whatever each row uses */
	.align {
		min-inline-size: calc(var(--space-5) * 3 - var(--space-1) * 2);
	}
	.logo {
		display: inline-grid;
		place-items: center;
		inline-size: var(--space-5);
		block-size: var(--space-5);
		border-radius: 50%;
		background: var(--mm-surface);
		box-shadow: 0 0 0 1px var(--mm-surface);
		color: var(--mm-text-2);
		overflow: hidden;
	}
	.logo + .logo {
		margin-inline-start: calc(var(--space-1) * -1);
	}
</style>
