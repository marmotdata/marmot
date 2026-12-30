<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { queryAuditHref } from '#lib/agents/links.ts';
	import { tableText } from '#lib/agents/figures.ts';
	import type { ResultTable } from '#lib/agents/api.ts';

	// A whole query result placed in an agent result. Every cell is printed as text, whatever the query returned.
	let { table, open = true }: { table: ResultTable; open?: boolean } = $props();

	let columns = $derived(table.columns ?? []);
	let rows = $derived(tableText(columns, table.rows ?? []));
	let auditHref = $derived(queryAuditHref(table.query_id));
</script>

{#snippet body()}
	<figure class="mm-stack">
		{#if table.title}
			<mm-text variant="label" block>{table.title}</mm-text>
		{/if}
		<div class="mm-table-wrap">
			<table class="mm-table mm-table--compact">
				<caption class="mm-visually-hidden">
					{table.title || m.agents_table_caption({ query: table.query })}
				</caption>
				<thead>
					<tr>
						{#each columns as column, index (index)}
							<th scope="col">{column}</th>
						{/each}
					</tr>
				</thead>
				<tbody>
					{#each rows as row, rowIndex (rowIndex)}
						<tr>
							{#each columns as column, index (`${column}-${index}`)}
								<td>{row[index]}</td>
							{/each}
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
		<figcaption>
			<mm-text variant="caption" tone="secondary">
				{#if auditHref}
					<mm-link muted href={auditHref}>
						{m.agents_table_from_query({ query: table.query })}
					</mm-link>
				{:else}
					{m.agents_table_from_query({ query: table.query })}
				{/if}
				{#if table.truncated}
					{m.agents_table_truncated()}
				{/if}
			</mm-text>
		</figcaption>
	</figure>
{/snippet}

{#if open}
	{@render body()}
{:else}
	<details class="fold">
		<summary>
			{m.agents_show_table({
				count: rows.length,
				formatted: formatNumber(rows.length)
			})}
		</summary>
		{@render body()}
	</details>
{/if}

<style>
	.fold > summary {
		display: inline-block;
		cursor: pointer;
		color: var(--mm-text-2);
		font: var(--text-dense);
		text-decoration: underline;
		text-decoration-color: var(--mm-rule);
		text-underline-offset: 3px;
	}
	.fold[open] > summary {
		margin-block-end: var(--space-2);
	}
	figure {
		--mm-gap: var(--space-2);
		margin-inline: 0;
	}
</style>
