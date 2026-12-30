<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import type { ResultQuery } from '#lib/agents/api.ts';

	// The queries a result's numbers came from, each linking to its record in the query audit, so a reader can check what was asked and what came back.
	let { queries }: { queries: ResultQuery[] } = $props();
</script>

{#if queries.length}
	<span class="used">
		<mm-icon name="database" size={16} aria-hidden="true"></mm-icon>
		<span>{m.agents_result_queries()}</span>
		{#each queries as query, index (query.query_id)}
			{#if index > 0}<span aria-hidden="true">·</span>{/if}
			<mm-link
				href={`${resolve('/query-audit')}?id=${encodeURIComponent(query.query_id)}`}
				title={query.statement}
			>
				{m.agents_result_query({ n: index + 1, source: query.source })}
			</mm-link>
		{/each}
	</span>
{/if}

<style>
	.used {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-2);
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
</style>
