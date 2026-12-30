import { listQuerySourceTables, listQuerySources } from '#lib/dataquery/api.ts';
import { qualifiedName } from '#lib/dataquery/format.ts';

// The tables a person queries most, for agents written around their own data. Read through the same governed listing the Query page uses, so only tables the person may query are ever offered.

/** One table a source can query. */
export interface AgentTable {
	source: string;
	/** The source's plugin, for its logo. */
	provider: string;
	name: string;
	queries: number;
}

/** The sources read for tables: the busiest few, so a quiet source never pushes out a busy one. */
const SOURCES_READ = 3;
const TABLES_PER_SOURCE = 50;

/** The tables of the person's busiest sources, most queried first, views left out. Empty when they may query nothing. */
export async function popularTables(): Promise<AgentTable[]> {
	const { sources } = await listQuerySources({ limit: 50 });
	const busiest = [...sources]
		.sort((a, b) => b.queries_last_week - a.queries_last_week || b.table_count - a.table_count)
		.slice(0, SOURCES_READ);
	const lists = await Promise.all(
		busiest.map((source) =>
			listQuerySourceTables(source.name, { limit: TABLES_PER_SOURCE })
				.then((tables) =>
					tables
						.filter((t) => t.type.toLowerCase() !== 'view')
						.map((t) => ({
							source: source.name,
							provider: source.plugin_id,
							// Two databases of one source can each have an orders
							name: t.database ? qualifiedName(t) : t.name,
							queries: t.queries,
							rows: t.row_count ?? 0
						}))
				)
				.catch(() => [])
		)
	);
	return lists
		.flat()
		.sort((a, b) => b.queries - a.queries || b.rows - a.rows)
		.map(({ source, provider, name, queries }) => ({ source, provider, name, queries }));
}

/** A table's key in a picker: its source and name together, since two sources can have a table of the same name. */
export function tableKey(table: Pick<AgentTable, 'source' | 'name'>): string {
	return `${table.source}/${table.name}`;
}

/** How a job names tables: by name, or as source.table where two chosen tables share a name. */
export function tableNames(tables: Pick<AgentTable, 'source' | 'name'>[]): string[] {
	return tables.map((t) =>
		tables.some((o) => o.name === t.name && o.source !== t.source)
			? `${t.source}.${t.name}`
			: t.name
	);
}
