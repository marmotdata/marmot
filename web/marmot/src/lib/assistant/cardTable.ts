import { html } from 'lit';
import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';
import type { QueryCard } from './api.ts';
import { cardCellFormat, formatCell } from './querycard.ts';

export type CardRow = { id: number; cells: string[] };

/** A query card's rows as a table shows them: each column in the model's format or the one its values call for, in the unit the catalogue states where units gives one, numbers in line on their last digit and the value as the source gave it in the tooltip. */
export function cardTable(
	card: QueryCard,
	units: string[] = []
): {
	columns: DataTableColumn<CardRow>[];
	rows: CardRow[];
} {
	const columns = card.columns.map((header, c): DataTableColumn<CardRow> => {
		const values = card.rows.map((row) => row[c]);
		const own = cardCellFormat(card, c, values);
		const format = { ...own, unit: own.unit ?? (units[c] || undefined) };
		const given = values.map((v) => (v ?? '').trim()).filter(Boolean);
		const numeric = given.length > 0 && given.every((v) => Number.isFinite(Number(v)));
		return {
			key: `c${c}`,
			header,
			align: numeric ? 'end' : undefined,
			// Narrower than the table's own 120px, so three columns fit the panel before it scrolls; a date such as 10 Mar 2026 needs a little more
			minWidth: format.format === 'date' ? 116 : 96,
			value: (row) => row.cells[c] ?? '',
			render: (row) => {
				const value = row.cells[c] ?? '';
				const text = formatCell(value, getLocale(), { ...format, dateLocale: dateLocale() });
				// The table clips what a column renders, so a long value ends in an ellipsis here and reads whole in its tooltip
				return html`<span
					style="min-inline-size:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"
					title=${value}
					>${text}</span
				>`;
			}
		};
	});
	return { columns, rows: card.rows.map((cells, id) => ({ id, cells })) };
}
