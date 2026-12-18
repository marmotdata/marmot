<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { AllowanceNeed, AllowanceNeeds } from '#lib/plugins/community.ts';

	// The question a pipeline's owner answers once: may this pipeline's community plugin reach these private endpoints, Unix sockets and local paths. The form that shows it records the answer when it saves.
	let { needs }: { needs: AllowanceNeeds } = $props();

	function line(n: AllowanceNeed): string {
		if (n.kind === 'path')
			return n.write
				? m.community_allow_path_write({ path: n.value })
				: m.community_allow_path_read({ path: n.value });
		if (n.value.startsWith('unix:')) return m.community_allow_socket({ path: n.value.slice(5) });
		return m.community_allow_host({ value: n.value });
	}

	let hosts = $derived(needs.needs.filter((n) => n.kind === 'host'));
	let refused = $derived(needs.private_hosts_allowed ? [] : hosts);
	let heading = $derived(
		needs.needs.length === 1 && hosts.length === 1 && refused.length === 0
			? m.community_allow_single_heading({ value: hosts[0].value })
			: m.community_allow_heading()
	);
</script>

<div class="mm-stack" style="--mm-gap: var(--space-3)" data-testid="allowance-confirm">
	<mm-callout tone="warning" {heading}>
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			<ul class="mm-stack needs" style="--mm-gap: var(--space-1)">
				{#each needs.needs as n (n.kind + n.value)}
					<li>{line(n)}</li>
				{/each}
			</ul>
			<p class="m-0">{m.community_allow_body()}</p>
		</div>
	</mm-callout>
	{#each refused as n (n.value)}
		<mm-callout tone="danger" compact heading={m.community_allow_refused({ value: n.value })}
		></mm-callout>
	{/each}
</div>

<style>
	.needs {
		margin: 0;
		padding-inline-start: var(--space-5);
	}
</style>
