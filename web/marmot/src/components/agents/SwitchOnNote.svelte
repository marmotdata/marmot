<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import type { SwitchOn } from '#lib/agents/api.ts';
	import { pipelineHref } from '#lib/agents/links.ts';
	import { bySource } from '#lib/agents/review.ts';

	// The tools and events an agent waits for, by pipeline, and who can switch them on. Saving an agent never does it, so this says so before saving and keeps saying it on the agent's page until they are on.
	let { needs, saved = false }: { needs: SwitchOn[]; saved?: boolean } = $props();

	let canSwitch = $derived(holdsAtRoot($myAccess, 'tool:manage'));
	let groups = $derived(bySource(needs.map((n) => ({ ...n, source: n.pipeline }))));
</script>

{#if needs.length}
	<mm-callout
		tone="warning"
		heading={saved ? m.agents_switch_heading_saved() : m.agents_switch_heading()}
	>
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			<ul class="needs">
				{#each groups as group (group.source)}
					<li>
						<mm-link href={pipelineHref(group.items[0].pipeline_id)}>{group.source}</mm-link>:
						{group.items.map((n) => n.title || n.name).join(', ')}
					</li>
				{/each}
			</ul>
			<span>{canSwitch ? m.agents_switch_you() : m.agents_switch_admin()}</span>
		</div>
	</mm-callout>
{/if}

<style>
	.needs {
		margin: 0;
		padding-inline-start: var(--space-5);
		list-style: disc;
	}
</style>
