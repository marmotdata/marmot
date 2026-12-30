import type { MRNParts } from '#lib/mrn.ts';

export interface AssetSource {
	name: string;
	last_sync_at: string;
	properties: Record<string, unknown>;
	priority: number;
}

export interface Environment {
	name: string;
	path: string;
	metadata: Record<string, unknown>;
}

export interface ExternalLink {
	name: string;
	url: string;
	icon?: string;
}

export interface EnrichedExternalLink extends ExternalLink {
	source: string;
	rule_id?: string;
	rule_name?: string;
}

/** The table that somebody said replaces another. */
export interface ReplacedBy {
	id: string;
	mrn: string;
	name: string;
	said_by: string;
	said_at: string;
	/** An owner said it too, or a second person where the table has no owner; only then does the new table go first. */
	confirmed: boolean;
	confirmed_by?: string;
	owned: boolean;
	/** Whether this person would confirm it by saying it too. */
	can_confirm?: boolean;
}

export interface Asset {
	id: string;
	name: string;
	mrn: string;
	/** The MRN taken apart by the server; absent on older responses. */
	mrn_parts?: MRNParts;
	type: string;
	providers: string[];
	description?: string; // Technical description (from plugins)
	user_description?: string; // User-provided notes
	tags: string[];
	created_at: string;
	updated_at: string;
	created_by: string;
	metadata: Record<string, unknown>;
	schema: Record<string, unknown>;
	parent_mrn?: string;
	/** Marmot put the tag sensitive on it for what somebody wrote on an earlier asset with its MRN. */
	protected_by_earlier?: boolean;
	replaced?: ReplacedBy;
	is_stub?: boolean; // Placeholder created from lineage before the asset was catalogued
	last_sync_at?: string;
	has_run_history: boolean;
	environments?: Record<string, Environment>;
	sources: AssetSource[];
	query?: string;
	query_language?: string;
	external_links?: ExternalLink[];
	/** Size from what the asset's plugin recorded; absent when no plugin said. */
	row_count?: number;
	column_count?: number;
	/** Bytes as the plugin last measured them; absent when none has lately. */
	size_bytes?: number;
	/** True when the pipeline that refreshes the asset has missed more than two runs' worth of time. */
	stale?: boolean;
	/** 0 to 4 from views over the last 30 days; 0 means not viewed recently. */
	popularity?: number;
	/** Markers people set on schema fields, merged onto the outline by schema key and dotted path. */
	field_annotations?: FieldAnnotation[];
	/** The columns that Marmot treats as personal data by itself, whatever is marked. */
	personal_columns?: PersonalColumn[];
	/** What has Marmot treat every column of the table as personal data. */
	held_by?: { by: 'tag' | 'term' | 'description' | 'name'; what?: string };
	/** What Marmot counted in the table's columns; absent for a source it does not count. */
	column_facts?: ColumnFact[];
	/** What the columns refer to by Marmot's own count, where the source declares nothing. */
	joins?: KnownJoin[];
	/** The columns that tests showed to hold one row for each value, where the source declares no such key. */
	tested_keys?: TestedKey[];
	table_facts?: TableFacts;
	/** What points to the table's columns. */
	pointed_from?: PointedFrom[];
}

/** What Marmot counted in one column, by its latest count. */
/** That the rows with one value of a column add up to the same as other rows, period by period. */
export interface RepeatedRows {
	id: string;
	value: { value: string };
	/** The value the other rows have, or none when they are all others. */
	with?: { value: string };
	same: { column: string; periods: number; of: number }[];
	differs?: string[];
	grain: string;
	/** Only the last periods were read. */
	latest?: boolean;
	/** Nothing says that the numbers add up, so only a person is shown it. */
	guess?: boolean;
	confirmed?: { by: string; at: string };
	checked_at: string;
	source: string;
}

export interface ColumnFact {
	id: string;
	column: string;
	rows: number;
	/** How many of the rows have no value. */
	empty: number;
	/** The values that many rows share, the most frequent first. */
	values?: { value: string; rows: number }[];
	/** How many more values there are that are not told. */
	other_values?: number;
	/** The lowest and the highest value of a column that names a period or a day. */
	first?: string;
	last?: string;
	repeats?: RepeatedRows[];
	checked_at: string;
	source: string;
}

export interface KnownJoin {
	id: string;
	columns: string[];
	to: string;
	to_mrn: string;
	to_columns: string[];
	/** The two sides are written differently and match as text. */
	as_text?: boolean;
	/** How many different values the columns have, and how many of them the other table has. */
	values?: number;
	values_found?: number;
	/** People's SQL has the join too, in `seen_in` when the person may view that. */
	seen?: boolean;
	seen_in?: string;
	/** Only a count that may be chance speaks for it, so only a person is shown it. */
	guess?: boolean;
	/** What leaves a guess open: the values only count up, or are few. */
	doubt?: 'counts_up' | 'few';
	confirmed?: { by: string; at: string };
	/** What was found since somebody confirmed it doesn't bear them out. */
	against?: boolean;
	checked_at: string;
	source: string;
}

/** What points to the same columns of a table: those declared or tested first, then those Marmot found. */
export interface PointedFrom {
	/** Absent when the source names none and the table has no key. */
	columns?: string[];
	tables: {
		table: string;
		mrn: string;
		/** Its own columns; absent where only the link of the two tables is known. */
		columns?: string[];
		declared_in?: string;
		tested_by?: string;
		tested?: string;
		/** When Marmot counted a join that nobody declared, and whether people's SQL has it too. */
		counted_at?: string;
		seen?: boolean;
		as_text?: boolean;
		confirmed?: { by: string; at: string };
		against?: boolean;
	}[];
	/** How many are left out. */
	more?: number;
	/** Set where there may be more than that. */
	at_least?: boolean;
}

/** Columns that a test of another tool looks at. */
export interface TestedKey {
	id: string;
	columns: string[];
	/** What ran the test, such as dbt. */
	source: string;
	/** The day it last passed; absent when no result is known. */
	tested?: string;
}

/** What else is known of a table: the keys its source declares, the lines people turned off and why nothing was counted. */
export interface TableFacts {
	key?: string[];
	/** The source keeps the key from repeating and does not only write it down. */
	key_enforced?: boolean;
	references?: {
		/** Names the line for turning it off, where only a test shows it. */
		id?: string;
		columns: string[];
		to: string;
		to_columns?: string[];
		/** Where it is declared, when two sources list keys of the table. */
		declared_in?: string;
		/** What tests it where no source declares it, and the day that last passed. */
		tested_by?: string;
		tested?: string;
	}[];
	turned_off?: { id: string; columns: string[]; by: string; at: string }[];
	uncounted?: {
		why: 'off' | 'too_large' | 'too_slow' | 'sensitive' | 'failed' | 'waiting';
		pipeline: string;
		pipeline_id: string;
	};
	/** What comes of Marmot taking the table to be about people, or who said that it isn't. */
	people?: {
		columns?: string[];
		/** The columns that speak of people. */
		signs?: string[];
		/** Whether models and public pages are kept from some columns for this alone. */
		rows_held?: boolean;
		/** The partitioned table of which it was said. */
		table?: string;
		not_by?: string;
		not_at?: string;
	};
}

export interface FieldAnnotation {
	schema: string;
	path: string;
	pii: boolean;
	certified: boolean;
	description?: string;
	glossary_terms: { id: string; name: string }[];
	updated_by?: string;
	updated_at: string;
}

/** Numbers beside the asset page's tabs; queries is absent for callers who may not read the query log. */
export interface AssetTabCounts {
	lineage: number;
	runs: number;
	agent_runs: number;
	queries?: number;
}

export interface GlossaryTerm {
	id: string;
	name: string;
	definition: string;
	created_at: string;
	updated_at: string;
	created_by?: string;
	created_by_username?: string;
}

export interface AssetTerm {
	term_id: string;
	term_name: string;
	definition: string;
	source: string; // "user" or "plugin:name"
	created_at: string;
	created_by?: string;
	created_by_username?: string;
}

export interface AssetsResponse {
	assets: Asset[];
	total: number;
	limit: number;
	offset: number;
	filters: {
		types: { [key: string]: number };
		providers: { [key: string]: number };
		tags: { [key: string]: number };
	};
}

export interface AssetSummaryResponse {
	types: { [key: string]: number };
	providers: { [key: string]: number };
	tags: { [key: string]: number };
}

export interface MetadataFieldSuggestion {
	field: string;
	type: string;
	example: unknown;
	count: number;
}

export interface MetadataValueSuggestion {
	value: string;
	count: number;
	example?: Asset;
}

export interface QueryToken {
	text: string;
	type: 'field' | 'operator' | 'value' | 'boolean' | 'text';
	color: string;
}

export interface Filters {
	types: string[];
	providers: string[];
	tags: string[];
	updatedAfter?: string;
}

/** A column that Marmot treats as personal data by itself, and what tells it so: its name, a tag or term, its description, or a field in or above it. */
export interface PersonalColumn {
	path: string;
	by: 'name' | 'label' | 'description' | 'field';
}
