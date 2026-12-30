<script lang="ts">
	import { resolve } from '$app/paths';
	import type { Asset, KnownJoin, TestedKey } from '#lib/assets/types.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { discoverPath, discoverPathname } from '#lib/mrn.ts';
	import { formatDate, formatNumber } from '#lib/utils/format.ts';
	import {
		columnList,
		howMany,
		referenced,
		runsOf,
		shareOf,
		sameIn,
		sameText,
		spanText,
		valueText,
		type ColumnKnown
	} from './columnFacts.ts';

	// All that is known of the open column, why, and the way to turn off what Marmot counted or a test showed. What the source declares is changed at the source.
	let {
		known,
		pointsTo,
		keyEnforced,
		provider,
		canEdit,
		busy,
		onturnoff,
		onundo,
		onright
	}: {
		known: ColumnKnown;
		/** The tables that the keys of this one lead to. */
		pointsTo: Asset[];
		keyEnforced: boolean;
		/** What the table is in, such as PostgreSQL. */
		provider: string;
		canEdit: boolean;
		busy: boolean;
		onturnoff: (id: string) => void;
		onundo: (id: string) => void;
		/** Says that a guess is right. */
		onright: (id: string) => void;
	} = $props();

	const href = (mrn: string | undefined) => {
		const path = mrn ? discoverPath(mrn) : '';
		return path ? resolve(discoverPathname(path)) : '';
	};

	function whyJoined(j: KnownJoin): string {
		const parts: string[] = [];
		if (j.values && j.values_found) {
			parts.push(
				j.values_found >= j.values
					? m.schema_known_join_all({ count: formatNumber(j.values), table: j.to })
					: m.schema_known_join_some({
							found: formatNumber(j.values_found),
							count: formatNumber(j.values),
							table: j.to
						})
			);
		}
		if (j.seen_in) parts.push(m.schema_known_join_seen_in({ place: j.seen_in }));
		else if (j.seen) parts.push(m.schema_known_join_seen());
		if (j.as_text) parts.push(m.schema_known_join_text());
		return parts.join(' ');
	}
</script>

{#snippet points(to: string, columns: string[], toColumns: string[] | undefined, link: string)}
	<p>
		{columns.length > 1
			? toColumns?.length
				? m.schema_known_columns_point_in({
						columns: columnList(columns),
						target: columnList(toColumns)
					})
				: m.schema_known_columns_point({ columns: columnList(columns) })
			: toColumns?.length
				? m.schema_known_points_in({ target: columnList(toColumns) })
				: m.schema_known_points_to()}
		{#if link}
			<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved in href() -->
			<a class="mm-link" href={link}>{to}</a>
		{:else}
			{to}
		{/if}
	</p>
{/snippet}

{#snippet notRight(id: string)}
	{#if canEdit}
		<mm-button
			size="sm"
			variant="ghost"
			icon="close"
			disabled={busy}
			data-line={id}
			onclick={() => onturnoff(id)}
		>
			{m.schema_known_not_right()}
		</mm-button>
	{/if}
{/snippet}

{#snippet right(id: string)}
	{#if canEdit}
		<mm-button size="sm" variant="ghost" icon="check" disabled={busy} onclick={() => onright(id)}>
			{m.schema_known_right()}
		</mm-button>
	{/if}
{/snippet}

{#snippet test(t: TestedKey)}
	<p class="from">
		{t.tested
			? m.schema_known_tested({ source: t.source, day: formatDate(`${t.tested}T00:00`) })
			: m.schema_known_test_unknown({ source: t.source })}
	</p>
	{@render notRight(t.id)}
{/snippet}

<div class="known">
	{#each known.words as w (w.asset_id)}
		<div>
			<p><a class="mm-link" href={resolve('/knowledge/[id]', { id: w.asset_id })}>{w.name}</a></p>
			{#if w.confirmed}
				<p class="from">
					{m.schema_known_confirmed({ name: w.confirmed.by, day: formatDate(w.confirmed.at) })}
				</p>
			{/if}
		</div>
	{/each}

	{#if known.key}
		<div>
			<p>
				{known.key.length > 1
					? m.schema_known_key_together({ columns: columnList(known.key) })
					: m.schema_known_key({ column: known.key[0] })}
			</p>
			<p class="from">
				{keyEnforced
					? m.schema_known_key_enforced({ provider })
					: m.schema_known_key_written({ provider })}
			</p>
			{#if known.keyTest}{@render test(known.keyTest)}{/if}
		</div>
	{/if}

	{#each known.tested as t (t.id)}
		<div>
			<p>
				{t.columns.length > 1
					? m.schema_known_key_together({ columns: columnList(t.columns) })
					: m.schema_known_key({ column: t.columns[0] })}
			</p>
			{@render test(t)}
		</div>
	{/each}

	{#each known.references as r (`${r.to}:${r.columns}:${r.to_columns}`)}
		<div>
			{@render points(r.to, r.columns, r.to_columns, href(referenced(r.to, pointsTo)?.mrn))}
			<p class="from">
				{r.tested_by
					? r.tested
						? m.schema_known_tested({
								source: r.tested_by,
								day: formatDate(`${r.tested}T00:00`)
							})
						: m.schema_known_test_unknown({ source: r.tested_by })
					: m.schema_known_declared_long({ provider: r.declared_in ?? provider })}
			</p>
			{#if r.id}{@render notRight(r.id)}{/if}
		</div>
	{/each}

	{#each known.joins as j (j.id)}
		<div>
			{@render points(j.to, j.columns, j.to_columns, href(j.to_mrn))}
			<p class="from">{whyJoined(j)}</p>
			<p class="from">
				{m.schema_known_counted_in({ day: formatDate(j.checked_at), source: j.source })}
			</p>
			{#if j.guess}
				<p class="from">
					{j.doubt === 'few'
						? m.schema_known_join_guess_few()
						: m.schema_known_join_guess_counts_up()}
				</p>
				{@render right(j.id)}
			{:else if j.confirmed}
				<p class="from">
					{m.schema_known_confirmed({ name: j.confirmed.by, day: formatDate(j.confirmed.at) })}
				</p>
				{#if j.against}<p>{m.schema_known_join_against()}</p>{/if}
			{/if}
			{@render notRight(j.id)}
		</div>
	{/each}

	{#if known.fact}
		{@const f = known.fact}
		{@const span = spanText(f)}
		{#each f.repeats ?? [] as r (r.id)}
			<div>
				<p>{sameText(r)}</p>
				<p class="from">{sameIn(r)}</p>
				{#if r.differs?.length}
					<p class="from">{m.schema_known_same_differs({ columns: columnList(r.differs) })}</p>
				{/if}
				<p class="from">
					{m.schema_known_counted_in({ day: formatDate(r.checked_at), source: r.source })}
				</p>
				{#if r.guess}
					<p class="from">
						{m.schema_known_guess({ columns: columnList(r.same.map((s) => s.column)) })}
					</p>
					{@render right(r.id)}
				{:else if r.confirmed}
					<p class="from">
						{m.schema_known_confirmed({ name: r.confirmed.by, day: formatDate(r.confirmed.at) })}
					</p>
				{/if}
				{@render notRight(r.id)}
			</div>
		{/each}
		{#if span || f.values?.length || f.empty}
			<div>
				{#if span}
					<p>{span}</p>
				{/if}
				{#if f.values?.length}
					<ul class="values">
						{#each f.values as v (v.value)}
							<li>
								<span class="what">{valueText(v.value)}</span>
								<span class="count">{formatNumber(v.rows)}</span>
								<span class="count">{shareOf(v.rows, f.rows)}</span>
							</li>
						{/each}
					</ul>
					{#if f.other_values}
						<p class="from">
							{m.schema_known_other_values({
								count: f.other_values,
								formatted: formatNumber(f.other_values)
							})}
						</p>
					{/if}
				{/if}
				{#if f.empty}
					<p>{m.schema_known_empty({ share: shareOf(f.empty, f.rows) })}</p>
				{/if}
				<p class="from">
					{f.rows
						? m.schema_known_counted_rows({
								rows: formatNumber(f.rows),
								day: formatDate(f.checked_at),
								source: f.source
							})
						: m.schema_known_counted_in({ day: formatDate(f.checked_at), source: f.source })}
				</p>
				{@render notRight(f.id)}
			</div>
		{/if}
	{/if}

	{#each known.pointedFrom as p (p.columns?.join())}
		<div>
			<p>
				{p.columns && p.columns.length > 1
					? m.schema_known_pointed_from_together({ columns: columnList(p.columns) })
					: m.schema_known_pointed_from()}
			</p>
			{#each runsOf(p.tables, provider) as run (run.how)}
				<ul class="tables">
					{#each run.tables as t (`${t.mrn}:${t.columns}`)}
						<li>
							<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved in href() -->
							<a class="mm-link" href={href(t.mrn)}>{t.table}</a>
							{#if t.columns}<span>{columnList(t.columns)}</span>{/if}
						</li>
					{/each}
				</ul>
				<p class="from">{run.how}</p>
			{/each}
			{#if p.more}
				<p class="from">
					{#if !p.tables.some((t) => t.declared_in)}
						{m.schema_known_more({ count: howMany(p.more, p.at_least) })}
					{:else}
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- another tab of this page, which has the keys but not what Marmot found -->
						<a class="mm-link" href="?tab=lineage">
							{m.schema_known_more({ count: howMany(p.more, p.at_least) })}
						</a>
					{/if}
				</p>
			{:else if p.at_least}
				<p class="from">{m.schema_known_maybe_more()}</p>
			{/if}
		</div>
	{/each}

	{#each known.turnedOff as t (t.id)}
		<div class="off">
			<span class="from">
				{t.by
					? m.schema_known_turned_off_by({ name: t.by, day: formatDate(t.at) })
					: m.schema_known_turned_off({ day: formatDate(t.at) })}
			</span>
			{#if canEdit}
				<mm-button
					size="sm"
					variant="ghost"
					disabled={busy}
					data-line={t.id}
					onclick={() => onundo(t.id)}
				>
					{m.glossary_undo()}
				</mm-button>
			{/if}
		</div>
	{/each}
</div>

<style>
	.known {
		display: grid;
		gap: var(--space-4);
		overflow-wrap: anywhere;
	}
	p {
		margin: 0;
	}
	.from,
	.count {
		color: var(--mm-text-2);
		font-variant-numeric: tabular-nums;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.tables li {
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-3);
	}
	/* So that each line says how the tables above it are known */
	.from + .tables {
		margin-block-start: var(--space-2);
	}
	.values {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto auto;
		gap: var(--space-1) var(--space-4);
	}
	.values + * {
		margin-block-start: var(--space-2);
	}
	.values li {
		display: grid;
		grid-column: 1 / -1;
		grid-template-columns: subgrid;
	}
	.values .count {
		text-align: end;
	}
	.known mm-button {
		margin-inline-start: calc(-1 * var(--space-2));
	}
	.off {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-1) var(--space-4);
	}
</style>
