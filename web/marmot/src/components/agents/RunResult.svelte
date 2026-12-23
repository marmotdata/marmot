<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { changeHref } from '#lib/agents/links.ts';
	import { renderResult, type Inline } from '#lib/agents/template.ts';
	import type { RunResult } from '#lib/agents/api.ts';
	import FigureChip from './FigureChip.svelte';
	import KnowledgeUsed from './KnowledgeUsed.svelte';
	import ResultTable from './ResultTable.svelte';
	import QueriesUsed from './QueriesUsed.svelte';
	import ShowMore from './ShowMore.svelte';

	// The text of a result. It was written by a model that read data nobody vetted, so every piece is printed as text: no markup, link or image in it is ever interpreted. The only links here are the ones this app builds itself, from figures and tables to the query audit and to the page of a change.
	// A preview shows the first paragraph, with its figures, and keeps the rest one click away; tables start folded unless tablesOpen
	let {
		result,
		preview = false,
		tablesOpen = true
	}: { result: RunResult; preview?: boolean; tablesOpen?: boolean } = $props();

	let rendered = $derived(renderResult(result));
	let expanded = $state(false);
	let lead = $derived(
		Math.max(
			0,
			rendered.blocks.findIndex((block) => block.kind !== 'table' && block.kind !== 'grid')
		)
	);
	let blocks = $derived(
		preview && !expanded ? rendered.blocks.slice(lead, lead + 1) : rendered.blocks
	);
	let hasMore = $derived(preview && rendered.blocks.length > 1);
</script>

{#snippet inline(parts: Inline[])}
	{#each parts as part, index (index)}
		{#if part.kind === 'figure'}
			{#if part.strong}
				<strong><FigureChip figure={part.figure} /></strong>
			{:else}
				<FigureChip figure={part.figure} />
			{/if}
		{:else if part.code}
			<code>{part.text}</code>
		{:else if part.strong}
			<strong>{part.text}</strong>
		{:else}
			{part.text}
		{/if}
	{/each}
{/snippet}

<div class="mm-stack" style="--mm-gap: var(--space-2)">
	{#if rendered.fromSummary && result.template?.trim()}
		<mm-text variant="caption" tone="secondary" block>{m.agents_result_fallback()}</mm-text>
	{/if}

	{#if rendered.blocks.length === 0}
		<mm-text variant="dense" tone="secondary" block>{m.agents_result_empty()}</mm-text>
	{:else}
		<div class="mm-prose result">
			{#each blocks as block, index (index)}
				{#if block.kind === 'paragraph'}
					<p>
						{#each block.lines as line, lineIndex (lineIndex)}
							{#if lineIndex > 0}<br />{/if}{@render inline(line)}
						{/each}
					</p>
				{:else if block.kind === 'list' && block.ordered}
					<ol start={block.start}>
						{#each block.items as item, itemIndex (itemIndex)}
							<li>{@render inline(item)}</li>
						{/each}
					</ol>
				{:else if block.kind === 'list'}
					<ul>
						{#each block.items as item, itemIndex (itemIndex)}
							<li>{@render inline(item)}</li>
						{/each}
					</ul>
				{:else if block.kind === 'grid'}
					<div class="mm-table-wrap">
						<table class="mm-table mm-table--compact">
							<thead>
								<tr>
									{#each block.header as cell, cellIndex (cellIndex)}
										<th scope="col">{@render inline(cell)}</th>
									{/each}
								</tr>
							</thead>
							<tbody>
								{#each block.rows as row, rowIndex (rowIndex)}
									<tr>
										{#each row as cell, cellIndex (cellIndex)}
											<td>{@render inline(cell)}</td>
										{/each}
									</tr>
								{/each}
							</tbody>
						</table>
					</div>
				{:else}
					<ResultTable table={block.table} open={tablesOpen} />
				{/if}
			{/each}
		</div>
		{#if hasMore}
			<ShowMore
				label={expanded ? m.agents_show_less() : m.agents_show_full_result()}
				{expanded}
				onclick={() => (expanded = !expanded)}
			/>
		{/if}
	{/if}
	{#each result.unknown_changes ?? [] as change (change.id)}
		<mm-link href={changeHref(change.id)}>{m.changes_open()}</mm-link>
	{/each}
	<QueriesUsed queries={result.queries ?? []} />
	<KnowledgeUsed entries={result.knowledge ?? []} />
</div>

<style>
	.result {
		overflow-wrap: anywhere;
	}
	/* Inline code is something to copy: mono on the sunken ground the system gives inline code */
	.result code {
		padding: 0 var(--space-1);
		border-radius: var(--radius-sm);
		background: var(--mm-sunken);
		font: var(--text-mono);
	}
	/* The prose style leaves list markers to the page; a numbered answer needs its numbers */
	.result ol,
	.result ul {
		padding-inline-start: var(--space-6);
	}
	.result ol {
		list-style: decimal;
	}
	.result ul {
		list-style: disc;
	}
</style>
