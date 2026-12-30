import type { Asset } from '#lib/assets/types.ts';

export interface LineageNode {
	id: string;
	type: string;
	asset: Asset;
	depth: number;
	/** Outcome of the latest run recorded against the asset. */
	last_run_status?: 'succeeded' | 'failed' | 'running';
	/** How many partitions a partitioned table has; their links are given as the table's. */
	partitions?: number;
	/** How many partitions hold its rows, when some are partitioned again. */
	lowest_partitions?: number;
}

export interface ColumnEdge {
	from_columns: string[];
	to_column: string;
	transform?: string;
	confidence?: number;
}

export interface LineageEdge {
	id: string;
	source: string;
	target: string;
	type: string;
	/** A linked edge is a link between sources, which Marmot made itself. */
	origin?: 'declared' | 'observed' | 'linked';
	observation_count?: number;
	last_seen_at?: string;
	job_mrn?: string;
	/** The pipeline, person or service account that declared the edge. */
	declared_by?: string;
	column_lineage?: ColumnEdge[];
	/** How many links of partitions the edge stands for, where it is given for their table. */
	partition_links?: number;
	/** How many partitions that hold rows are linked, by any job; none when the table itself is. */
	linked_partitions?: number;
	/** Which those are, where they are up to six and not the whole table. */
	linked_partition_mrns?: string[];
	/** The one partition whose link it is. */
	partition?: string;
}

export interface LineageResponse {
	nodes: LineageNode[];
	edges: LineageEdge[];
	/** How many links between sources are left out, where one asset has very many. */
	more_links?: number;
}
