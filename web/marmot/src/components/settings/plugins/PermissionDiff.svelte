<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import {
		growthLines,
		resourceChange,
		type PermissionGrowth,
		type Resources
	} from '#lib/plugins/permissions.ts';

	// What an update adds to what was approved, and only that; a change to the resources it expects to need is shown apart, since it needs no new approval
	let {
		growth,
		before,
		after
	}: {
		growth: PermissionGrowth | null | undefined;
		before?: Resources;
		after?: Resources;
	} = $props();

	let added = $derived(growthLines(growth));
	let resources = $derived(resourceChange(before, after));
</script>

<div class="mm-stack" style="--mm-gap: var(--space-3)">
	{#if added.length > 0}
		<mm-list aria-label={m.community_diff_added_label()}>
			{#each added as line, i (i)}
				<mm-list-item>
					<mm-tag slot="start">{m.community_diff_new()}</mm-tag>
					{line.text}
				</mm-list-item>
			{/each}
		</mm-list>
	{:else}
		<mm-text block variant="dense" tone="secondary">{m.community_diff_nothing_new()}</mm-text>
	{/if}
	{#if resources.length > 0}
		<mm-list aria-label={m.community_diff_resources_label()}>
			{#each resources as line, i (i)}
				<mm-list-item>
					<mm-tag slot="start">{m.community_diff_changed()}</mm-tag>
					{line.text}
				</mm-list-item>
			{/each}
		</mm-list>
		<mm-text block variant="caption" tone="secondary">{m.community_diff_resources_note()}</mm-text>
	{/if}
</div>
