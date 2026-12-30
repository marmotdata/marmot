export type JsonValue =
	string | number | boolean | null | JsonValue[] | { [key: string]: JsonValue };

export interface Field {
	/** The name after those of the rows above it, such as customer.email or lines[].sku. */
	name: string;
	/** What markers on the field are kept under, when that is not its name without the signs of lists: only the fields it is in count, not an option or a record above it, and $ is the whole schema. */
	path?: string;
	type: string;
	description?: string;
	format?: string;
	required?: boolean;
	/** Set when the source marks the column as part of the primary key. */
	primaryKey?: boolean;
	fields?: Field[];
	items?: {
		type: string;
		fields?: Field[];
	};
	$ref?: string;
	indentLevel?: number;
	enum?: unknown[];
	default?: unknown;
	pattern?: string;
	minimum?: number;
	maximum?: number;
	minLength?: number;
	maxLength?: number;
	examples?: unknown[];
	const?: unknown;
}

export interface SchemaSection {
	name: string;
	schema: unknown;
}

export interface SchemaProcessingResult {
	fields: Field[];
	example: unknown;
}

export type SchemaType = 'json' | 'avro' | 'protobuf' | 'dbt' | 'sql';
