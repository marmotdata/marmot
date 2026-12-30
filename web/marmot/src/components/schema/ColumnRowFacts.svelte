<script lang="ts">
	import type { TestedKey } from '#lib/assets/types.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatDate, formatNumber } from '#lib/utils/format.ts';
	import {
		columnList,
		howMany,
		howPointed,
		pointedBesideKey,
		sameIn,
		sameText,
		spanText,
		valueText,
		type ColumnKnown
	} from './columnFacts.ts';

	// What is known of a column in its row of the outline: a line each, with where it is from and from when in a few words.
	let { column, known, provider }: { column: string; known: ColumnKnown; provider: string } =
		$props();

	const SHOWN = 5;

	let span = $derived(known.fact ? spanText(known.fact) : '');
	let values = $derived(known.fact?.values ?? []);
	let more = $derived(Math.max(values.length - SHOWN, 0) + (known.fact?.other_values ?? 0));

	// A line about several columns stands on the first of them
	const leads = (columns: string[]) => columns[0]?.toLowerCase() === column.toLowerCase();
	const testedBy = (t: Pick<TestedKey, 'source' | 'tested'>) =>
		t.tested
			? m.schema_known_tested_short({ source: t.source, day: formatDate(`${t.tested}T00:00`) })
			: m.schema_known_test_unknown_short({ source: t.source });
	const target = (to: string, columns?: string[]) =>
		columns?.length ? `${to}.${columnList(columns)}` : to;
</script>

{#each known.words as w (w.asset_id)}
	<span class="line">
		<span class="said">{w.name}</span>
		{#if w.confirmed}
			<span class="from">
				{m.schema_known_by({ name: w.confirmed.by, day: formatDate(w.confirmed.at) })}
			</span>
		{/if}
	</span>
{/each}
{#if known.key && leads(known.key)}
	<span class="line">
		<span class="said">
			{known.key.length > 1
				? m.schema_known_key_together({ columns: columnList(known.key) })
				: m.schema_known_key({ column: known.key[0] })}
		</span>
		<span class="from">
			{known.keyTest ? testedBy(known.keyTest) : m.schema_known_declared({ provider })}
		</span>
	</span>
{/if}
{#each known.tested as t (t.id)}
	{#if leads(t.columns)}
		<span class="line">
			<span class="said">
				{t.columns.length > 1
					? m.schema_known_key_together({ columns: columnList(t.columns) })
					: m.schema_known_key({ column: t.columns[0] })}
			</span>
			<span class="from">{testedBy(t)}</span>
		</span>
	{/if}
{/each}
{#each known.references as r (`${r.to}:${r.columns}:${r.to_columns}`)}
	{#if leads(r.columns)}
		<span class="line">
			<span class="said">
				{r.columns.length > 1
					? m.schema_known_points_together({
							columns: columnList(r.columns.slice(1)),
							target: target(r.to, r.to_columns)
						})
					: m.schema_known_points({ target: target(r.to, r.to_columns) })}
			</span>
			<span class="from">
				{r.tested_by
					? testedBy({ source: r.tested_by, tested: r.tested })
					: m.schema_known_declared({ provider: r.declared_in ?? provider })}
			</span>
		</span>
	{/if}
{/each}
{#each known.joins as j (j.id)}
	{#if leads(j.columns)}
		<span class="line">
			<span class="said">
				{j.columns.length > 1
					? m.schema_known_points_together({
							columns: columnList(j.columns.slice(1)),
							target: target(j.to, j.to_columns)
						})
					: m.schema_known_points({ target: target(j.to, j.to_columns) })}
			</span>
			<span class="from">
				{#if j.confirmed}
					{m.schema_known_confirmed_short({
						name: j.confirmed.by,
						day: formatDate(j.confirmed.at)
					})}{#if j.against}, {m.schema_known_unsure_since()}{/if}
				{:else}
					{j.guess
						? m.schema_known_counted_guess({ day: formatDate(j.checked_at) })
						: m.schema_known_counted({ day: formatDate(j.checked_at) })}
				{/if}
			</span>
		</span>
	{/if}
{/each}
{#each pointedBesideKey(known) as p (p.columns?.join())}
	{@const first = p.tables[0]}
	{@const others = p.tables.length - 1 + (p.more ?? 0)}
	{#if first && leads(p.columns ?? [])}
		<span class="line">
			<span class="said">
				{p.columns && p.columns.length > 1
					? m.schema_known_pointed_by_together({
							columns: columnList(p.columns.slice(1)),
							source: target(first.table, first.columns)
						})
					: m.schema_known_pointed_by({ source: target(first.table, first.columns) })}
			</span>
			{#if others}
				<span class="from">{m.schema_known_more({ count: howMany(others, p.at_least) })}</span>
			{:else}
				<span class="from">{howPointed(first, provider)}</span>
			{/if}
		</span>
	{/if}
{/each}
{#if known.fact && span}
	<span class="line">
		<span class="said">{span}</span>
		<span class="from">{m.schema_known_counted({ day: formatDate(known.fact.checked_at) })}</span>
	</span>
{/if}
{#each known.fact?.repeats ?? [] as r (r.id)}
	<span class="line">
		<span class="said">{sameText(r)}</span>
		<span class="from">
			{r.guess ? `${m.schema_known_unsure()}, ${sameIn(r)}` : sameIn(r)}{#if !values.length}, {m.schema_known_counted(
					{
						day: formatDate(r.checked_at)
					}
				)}{/if}
		</span>
	</span>
{/each}
{#if known.fact && values.length}
	<span class="line">
		<span class="said values">
			{#each values.slice(0, SHOWN) as v (v.value)}
				<span class="value">
					<span class="what">{valueText(v.value)}</span>
					<span class="count">{formatNumber(v.rows)}</span>
				</span>
			{/each}
			{#if more}
				<span class="from">{m.schema_known_more({ count: formatNumber(more) })}</span>
			{/if}
		</span>
		<span class="from">{m.schema_known_counted({ day: formatDate(known.fact.checked_at) })}</span>
	</span>
{/if}

<style>
	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 var(--space-3);
	}
	.said {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.values {
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-3);
	}
	.value {
		display: inline-flex;
		gap: var(--space-1);
		min-width: 0;
	}
	.what {
		overflow: hidden;
		max-inline-size: 24ch;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	/* The compact outline gives one line, and what has no room on it ends in an ellipsis, which only running text gets */
	:global([density='compact']) :is(.line, .values, .value, .what) {
		display: inline;
	}
	:global([density='compact']) .what {
		max-inline-size: none;
	}
	:global([density='compact']) :is(.line + .line, .said + .from, .value + .value, .value + .from) {
		margin-inline-start: var(--space-3);
	}
	:global([density='compact']) .count {
		margin-inline-start: var(--space-1);
	}
	.count,
	.from {
		color: var(--mm-text-2);
		font: var(--text-caption);
		line-height: inherit;
		font-variant-numeric: tabular-nums;
	}
</style>
