<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import {
		permissionLines,
		type PermissionKind,
		type Permissions
	} from '#lib/plugins/permissions.ts';

	// What a community plugin may do, one plain sentence per rule, with the exact rules folded under "Show details"
	let {
		permissions,
		pipeline,
		label
	}: {
		permissions: Permissions;
		/** Names the pipeline a workload identity signs in as, when the list is about one pipeline. */
		pipeline?: string;
		label: string;
	} = $props();

	let lines = $derived(permissionLines(permissions, pipeline));

	const ICONS: Record<PermissionKind, string> = {
		network: 'lan',
		files: 'folder',
		capability: 'extension',
		sign_in: 'key',
		resources: 'speed'
	};
</script>

{#if lines.length === 0}
	<mm-text block variant="dense" tone="secondary">{m.community_perm_none()}</mm-text>
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-2)">
		<mm-list aria-label={label}>
			{#each lines as line, i (i)}
				<mm-list-item>
					<mm-icon slot="start" name={ICONS[line.kind]} aria-hidden="true"></mm-icon>
					{line.text}
				</mm-list-item>
			{/each}
		</mm-list>
		<mm-disclosure summary={m.community_show_details()}>
			<ul class="mm-stack rules" style="--mm-gap: var(--space-1)">
				{#each lines as line, i (i)}
					<li class="mm-mono mm-caption">{line.rule}</li>
				{/each}
			</ul>
		</mm-disclosure>
	</div>
{/if}

<style>
	.rules {
		list-style: none;
		margin: 0;
		padding: 0;
		overflow-wrap: anywhere;
	}
</style>
