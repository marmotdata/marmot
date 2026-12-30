<script lang="ts">
	import '@marmotdata/elements/data-table.js';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { UNSORTED } from '#lib/land/body.ts';
	import type { LandFile, LandPlace } from '#lib/land/file.ts';
	import { nameOf, unknownIn } from '#lib/land/words.ts';
	import { m } from '#lib/paraglide/messages.js';

	// The numbers of the land in rows, for whoever would rather read them, and where there are too few places to draw.
	let { file, hrefOf }: { file: LandFile; hrefOf: (place: LandPlace) => string | null } = $props();

	const rows = $derived(
		file.places.map((p) => ({
			id: p.id,
			name: nameOf(p),
			href: hrefOf(p),
			things: p.count.things,
			depend: p.count.depend,
			unknown: unknownIn(p),
			fresh: p.count.new,
			wrong: p.count.wrong
		}))
	);
	type Row = (typeof rows)[number];

	/** A number nobody knows has no column, so that it isn't read as none. */
	const columns = $derived.by((): DataTableColumn[] => {
		const numbers: [keyof Row, string][] = [
			['things', m.land_col_things()],
			['depend', m.land_col_depend()],
			['unknown', m.land_key_unknown()],
			['fresh', m.land_key_new()],
			['wrong', m.land_key_wrong()]
		];
		return [
			{
				key: 'name',
				header: m.land_col_place(),
				minWidth: 130,
				href: (r: Row) => r.href ?? undefined
			},
			...numbers
				.filter(([key]) => rows.some((r) => r.id !== UNSORTED && r[key] !== undefined))
				.map(([key, header]): DataTableColumn => ({ key, header, type: 'number', minWidth: 92 }))
		];
	});
</script>

<mm-data-table label={m.land_heading()} row-key="id" height="auto" {columns} {rows}></mm-data-table>
