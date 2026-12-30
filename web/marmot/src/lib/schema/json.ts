import type { Field } from './types.ts';
import { jsonSchemaProblem } from './jsonSchemaCheck.ts';

export interface JsonSchemaObject {
	$ref?: string;
	$schema?: string;
	type?: string | string[];
	/** The type BigQuery itself has for a column, which JSON has no name for. */
	bigQueryType?: string;
	format?: string;
	description?: string;
	title?: string;
	properties?: Record<string, JsonSchemaObject>;
	patternProperties?: Record<string, JsonSchemaObject>;
	required?: string[];
	items?: JsonSchemaObject;
	enum?: unknown[];
	default?: unknown;
	const?: unknown;
	example?: unknown;
	examples?: unknown[];
	pattern?: string;
	minimum?: number;
	maximum?: number;
	minLength?: number;
	maxLength?: number;
	anyOf?: JsonSchemaObject[];
	oneOf?: JsonSchemaObject[];
	allOf?: JsonSchemaObject[];
	not?: JsonSchemaObject;
	[key: string]: unknown;
}

function isJsonSchemaObject(value: unknown): value is JsonSchemaObject {
	return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// Names that only the way a schema is written gives a row, such as one of several options, stand between these until the fields are done, see placed.
const row = (name: string) => `\uE000${name}\uE001`;
const rowName = /\uE000([^\uE001]*)\uE001/g;
const ROOT = row('root');

/** Gives each field its shown name and the path of the field itself. */
function placed(fields: Field[]): Field[] {
	return fields.map((f) => {
		const name = f.name.replace(`${ROOT}.`, '').replace(rowName, '$1');
		const path =
			f.name
				.replace(/\.?\uE000[^\uE001]*\uE001/g, '')
				.replaceAll('[]', '')
				.replace(f.name.startsWith('\uE000') ? /^\./ : '', '') || '$';
		return path === name.replaceAll('[]', '') ? { ...f, name } : { ...f, name, path };
	});
}

export function resolveRef(ref: string, rootSchema: JsonSchemaObject): JsonSchemaObject | null {
	if (!ref?.startsWith('#/')) return null;

	const parts = ref.substring(2).split('/');
	let current: unknown = rootSchema;

	for (const part of parts) {
		if (!isJsonSchemaObject(current) || !(part in current)) return null;
		current = (current as Record<string, unknown>)[part];
	}

	return isJsonSchemaObject(current) ? current : null;
}

export function getSchemaNameFromRef(ref: string): string {
	if (!ref) return 'unknown';
	return ref.split('/').pop() || 'unknown';
}

export function getFieldType(fieldSchema: JsonSchemaObject | null | undefined): string {
	if (!fieldSchema) return 'unknown';

	if (fieldSchema.$ref) {
		return `ref(${getSchemaNameFromRef(fieldSchema.$ref)})`;
	}

	if (fieldSchema.type === 'array') {
		if (fieldSchema.items?.$ref) {
			return `array<${getSchemaNameFromRef(fieldSchema.items.$ref)}>`;
		}
		const itemType = fieldSchema.items?.bigQueryType || fieldSchema.items?.type || 'any';
		return `array<${itemType}>`;
	}

	if (fieldSchema.bigQueryType) {
		return fieldSchema.bigQueryType;
	}

	if (fieldSchema.enum) {
		return `enum`;
	}

	if (fieldSchema.anyOf) {
		return 'anyOf';
	}

	if (fieldSchema.oneOf) {
		return 'oneOf';
	}

	if (fieldSchema.allOf) {
		return 'allOf';
	}

	if (fieldSchema.not) {
		return 'not';
	}

	if (fieldSchema.type instanceof Array) {
		return fieldSchema.type.join(' | ');
	}

	return fieldSchema.type || 'any';
}

export function processPatternProperties(
	patternProperties: Record<string, JsonSchemaObject> | undefined,
	rootSchema: JsonSchemaObject = {},
	depth = 0,
	parentPath = ''
): Field[] {
	const fields: Field[] = [];

	if (!patternProperties || typeof patternProperties !== 'object') {
		return fields;
	}

	Object.entries(patternProperties).forEach(([pattern, schemaValue]) => {
		const schema = schemaValue as JsonSchemaObject;
		const fullPath = parentPath ? `${parentPath}.{pattern: ${pattern}}` : `{pattern: ${pattern}}`;
		fields.push({
			name: fullPath,
			type: getFieldType(schema),
			description: schema.description || `Fields matching pattern: ${pattern}`,
			pattern: pattern,
			required: false,
			indentLevel: depth,
			format: schema.format,
			minimum: schema.minimum,
			maximum: schema.maximum,
			minLength: schema.minLength,
			maxLength: schema.maxLength,
			examples: schema.examples || (schema.example ? [schema.example] : undefined),
			enum: schema.enum,
			default: schema.default
		});

		const nestedFields = processSchemaRecursively(
			`{${pattern}}`,
			schema,
			rootSchema,
			depth,
			parentPath
		);
		if (nestedFields.length > 0) {
			fields.push(...nestedFields.slice(1));
		}
	});

	return fields;
}

export function processComposition(
	fieldName: string,
	fieldSchema: JsonSchemaObject,
	rootSchema: JsonSchemaObject = {},
	depth = 0,
	parentPath = ''
): Field[] {
	const fields: Field[] = [];
	const fullPath = parentPath ? `${parentPath}.${fieldName}` : fieldName;

	if (fieldSchema.anyOf) {
		fields.push({
			name: fullPath,
			type: 'anyOf',
			description: fieldSchema.description || 'One or more of the following schemas',
			required: false,
			indentLevel: depth
		});

		fieldSchema.anyOf.forEach((schema: JsonSchemaObject, index: number) => {
			const optionName = row(schema.title || schema.description || `Option ${index + 1}`);

			if (!schema.properties && !schema.type && fieldSchema.properties) {
				const mergedSchema: JsonSchemaObject = {
					type: 'object',
					properties: fieldSchema.properties,
					required: schema.required || []
				};
				fields.push(
					...processSchemaRecursively(optionName, mergedSchema, rootSchema, depth + 1, fullPath)
				);
			} else {
				fields.push(
					...processSchemaRecursively(optionName, schema, rootSchema, depth + 1, fullPath)
				);
			}
		});
	}

	if (fieldSchema.oneOf) {
		fields.push({
			name: fullPath,
			type: 'oneOf',
			description: fieldSchema.description || 'Exactly one of the following schemas',
			required: false,
			indentLevel: depth
		});

		fieldSchema.oneOf.forEach((schema: JsonSchemaObject, index: number) => {
			const optionName = row(schema.title || schema.description || `Option ${index + 1}`);

			if (!schema.properties && !schema.type && fieldSchema.properties) {
				const mergedSchema: JsonSchemaObject = {
					type: 'object',
					properties: fieldSchema.properties,
					required: schema.required || []
				};
				fields.push(
					...processSchemaRecursively(optionName, mergedSchema, rootSchema, depth + 1, fullPath)
				);
			} else {
				fields.push(
					...processSchemaRecursively(optionName, schema, rootSchema, depth + 1, fullPath)
				);
			}
		});
	}

	if (fieldSchema.allOf) {
		const mergedSchema: {
			type: string;
			properties: Record<string, JsonSchemaObject>;
			required: string[];
		} = {
			type: 'object',
			properties: {},
			required: []
		};

		fieldSchema.allOf.forEach((schema: JsonSchemaObject) => {
			let current = schema;
			if (current.$ref) {
				const resolved = resolveRef(current.$ref, rootSchema);
				if (resolved) current = resolved;
			}

			if (current.properties) {
				Object.assign(mergedSchema.properties, current.properties);
			}
			if (current.required) {
				mergedSchema.required.push(...current.required);
			}
		});

		if (mergedSchema.properties && Object.keys(mergedSchema.properties).length > 0) {
			Object.entries(mergedSchema.properties).forEach(([name, schema]) => {
				const isRequired = mergedSchema.required.includes(name);
				const nestedFields = processSchemaRecursively(name, schema, rootSchema, depth, fullPath);

				if (nestedFields.length > 0) {
					nestedFields[0].required = isRequired;
				}

				fields.push(...nestedFields);
			});
		} else {
			fields.push({
				name: fullPath,
				type: 'allOf',
				description: fieldSchema.description || 'All of the following schemas',
				required: false,
				indentLevel: depth
			});
		}
	}

	if (fieldSchema.not) {
		fields.push({
			name: fullPath,
			type: 'not',
			description: fieldSchema.description || 'Must not match the following schema',
			required: false,
			indentLevel: depth
		});

		fields.push(
			...processSchemaRecursively(
				row(`${fieldName.replace(rowName, '$1')} (not)`),
				fieldSchema.not,
				rootSchema,
				depth + 1,
				fullPath
			)
		);
	}

	return fields;
}

export function processSchemaRecursively(
	fieldName: string,
	fieldSchema: JsonSchemaObject,
	rootSchema: JsonSchemaObject = {},
	depth = 0,
	parentPath = ''
): Field[] {
	if (!fieldSchema) return [];

	const fields: Field[] = [];
	const fullPath = parentPath ? `${parentPath}.${fieldName}` : fieldName;

	if (fieldSchema.$ref) {
		const resolvedSchema = resolveRef(fieldSchema.$ref, rootSchema);
		if (resolvedSchema) {
			return processSchemaRecursively(fieldName, resolvedSchema, rootSchema, depth, parentPath);
		} else {
			fields.push({
				name: fullPath,
				type: `ref(${getSchemaNameFromRef(fieldSchema.$ref)})`,
				description: fieldSchema.description,
				required: false,
				indentLevel: depth
			});
			return fields;
		}
	}

	if (fieldSchema.anyOf || fieldSchema.oneOf || fieldSchema.allOf || fieldSchema.not) {
		return processComposition(fieldName, fieldSchema, rootSchema, depth, parentPath);
	}

	if (fieldSchema.const !== undefined) {
		fields.push({
			name: fullPath,
			type: 'const',
			description: fieldSchema.description,
			format: fieldSchema.format,
			required: false,
			const: fieldSchema.const,
			examples: fieldSchema.examples || (fieldSchema.example ? [fieldSchema.example] : undefined),
			indentLevel: depth
		});
		return fields;
	}

	const field: Field = {
		name: fullPath,
		type: getFieldType(fieldSchema),
		description: fieldSchema.description,
		format: fieldSchema.format,
		required: false,
		enum: fieldSchema.enum,
		default: fieldSchema.default,
		pattern: fieldSchema.pattern,
		minimum: fieldSchema.minimum,
		maximum: fieldSchema.maximum,
		minLength: fieldSchema.minLength,
		maxLength: fieldSchema.maxLength,
		examples: fieldSchema.examples || (fieldSchema.example ? [fieldSchema.example] : undefined),
		const: fieldSchema.const,
		indentLevel: depth
	};

	fields.push(field);

	if (fieldSchema.type === 'object') {
		if (fieldSchema.properties) {
			Object.entries(fieldSchema.properties).forEach(([name, schema]) => {
				const isRequired = (fieldSchema.required || []).includes(name);
				const nestedFields = processSchemaRecursively(
					name,
					schema,
					rootSchema,
					depth + 1,
					fullPath
				);

				if (nestedFields.length > 0) {
					nestedFields[0].required = isRequired;
				}

				fields.push(...nestedFields);
			});
		}

		if (fieldSchema.patternProperties) {
			fields.push(
				...processPatternProperties(fieldSchema.patternProperties, rootSchema, depth + 1, fullPath)
			);
		}
	}

	if (fieldSchema.type === 'array' && fieldSchema.items) {
		if (fieldSchema.items.type === 'object' && fieldSchema.items.properties) {
			Object.entries(fieldSchema.items.properties).forEach(([name, schema]) => {
				const isRequired = (fieldSchema.items?.required || []).includes(name);
				const nestedFields = processSchemaRecursively(
					name,
					schema,
					rootSchema,
					depth + 1,
					`${fullPath}[]`
				);

				if (nestedFields.length > 0) {
					nestedFields[0].required = isRequired;
				}

				fields.push(...nestedFields);
			});
		} else {
			const nestedFields = processSchemaRecursively(
				`${fieldName}[]`,
				fieldSchema.items,
				rootSchema,
				depth + 1,
				parentPath
			);
			fields.push(...nestedFields);
		}
	}

	return fields;
}

export function processField(
	fieldName: string,
	fieldSchema: JsonSchemaObject,
	required: string[] = [],
	rootSchema: JsonSchemaObject = {},
	depth = 0
): Field[] {
	if (!fieldSchema) return [];

	try {
		const fields = processSchemaRecursively(fieldName, fieldSchema, rootSchema, depth);

		if (fields.length > 0) {
			fields[0].required = required.includes(fieldName);
		}

		return fields;
	} catch (err) {
		console.error(`Error processing field ${fieldName}:`, err);
		return [
			{
				name: fieldName,
				type: 'error',
				description: `Error processing field: ${err instanceof Error ? err.message : String(err)}`,
				required: false,
				indentLevel: depth
			}
		];
	}
}

export function extractExamples(schema: JsonSchemaObject): unknown {
	if (schema.examples && Array.isArray(schema.examples)) {
		return schema.examples.length === 1 ? schema.examples[0] : schema.examples;
	}

	if (schema.example !== undefined) {
		return schema.example;
	}

	return null;
}

export function processJsonSchema(schemaSection: unknown): Field[] {
	if (!schemaSection) return [];

	try {
		let schema: JsonSchemaObject;

		if (typeof schemaSection === 'string') {
			if (
				schemaSection.includes('type: object') &&
				(schemaSection.includes('properties:') || schemaSection.includes('\nproperties:'))
			) {
				try {
					const fields: Field[] = [];
					const lines = schemaSection.split('\n');

					const titleMatch = schemaSection.match(/title:\s*(.+?)(\n|$)/);
					const descMatch = schemaSection.match(/description:\s*(.+?)(\n|$)/);

					fields.push({
						name: titleMatch ? titleMatch[1].trim() : 'root',
						path: '$',
						type: 'object',
						description: descMatch ? descMatch[1].trim() : undefined,
						required: true,
						indentLevel: 0
					});

					let inProperties = false;
					let propertyIndent = 0;

					for (let i = 0; i < lines.length; i++) {
						const line = lines[i];
						const trimmedLine = line.trim();

						if (trimmedLine === 'properties:') {
							inProperties = true;
							propertyIndent = line.search(/\S/);
							continue;
						}

						if (inProperties) {
							const currentIndent = line.search(/\S/);

							if (currentIndent === propertyIndent + 2 && !trimmedLine.startsWith('-')) {
								const propertyName = trimmedLine.split(':')[0].trim();

								let propertyType = 'unknown';
								let propertyDesc = undefined;

								for (let j = i + 1; j < i + 5 && j < lines.length; j++) {
									const propLine = lines[j].trim();
									if (propLine.startsWith('type:')) {
										propertyType = propLine.split(':')[1].trim();
									} else if (propLine.startsWith('description:')) {
										propertyDesc = propLine.substring(propLine.indexOf(':') + 1).trim();
									}
								}

								fields.push({
									name: propertyName,
									type: propertyType,
									description: propertyDesc,
									required: schemaSection.includes(`required:\n  - ${propertyName}`),
									indentLevel: 1
								});
							}
						}
					}

					return fields;
				} catch {
					return [
						{
							name: 'root',
							path: '$',
							type: 'object',
							description: 'JSON Schema in YAML format'
						}
					];
				}
			}

			try {
				schema = JSON.parse(schemaSection);
			} catch {
				return [
					{
						name: 'root',
						path: '$',
						type: 'object',
						description: 'JSON Schema (parsing needed)'
					}
				];
			}
		} else {
			schema = schemaSection as JsonSchemaObject;
		}

		const fields: Field[] = [];

		if (schema.anyOf || schema.oneOf || schema.allOf || schema.not) {
			fields.push(...processComposition(ROOT, schema, schema, 0, ''));
		}

		if (
			schema.type === 'object' ||
			(Array.isArray(schema.type) && schema.type.includes('object'))
		) {
			if (schema.properties) {
				Object.entries(schema.properties).forEach(([fieldName, fieldSchema]) => {
					const isRequired = (schema.required || []).includes(fieldName);
					const fieldResults = processSchemaRecursively(fieldName, fieldSchema, schema, 0, '');

					if (fieldResults.length > 0) {
						fieldResults[0].required = isRequired;
					}

					fields.push(...fieldResults);
				});
			}

			if (schema.patternProperties) {
				fields.push(...processPatternProperties(schema.patternProperties, schema, 0, ''));
			}
		}

		if (fields.length === 0) {
			fields.push(...processSchemaRecursively(ROOT, schema, schema, 0, ''));
		}

		return placed(fields);
	} catch (error) {
		return [
			{
				name: 'Error',
				type: 'error',
				description: `Failed to process JSON schema: ${error instanceof Error ? error.message : String(error)}`
			}
		];
	}
}

export function validateJsonSchema(schema: unknown): { message: string }[] {
	if (!schema) return [];

	try {
		let schemaObj = schema;
		if (typeof schema === 'string') {
			try {
				schemaObj = JSON.parse(schema);
			} catch (e) {
				return [{ message: e instanceof Error ? e.message : String(e) }];
			}
		}

		if (schemaObj && typeof schemaObj === 'object') {
			const schemaCopy = JSON.parse(JSON.stringify(schemaObj));

			if (schemaCopy.example) delete schemaCopy.example;
			if (schemaCopy.examples) delete schemaCopy.examples;

			const problem = jsonSchemaProblem(schemaCopy);
			return problem ? [{ message: problem }] : [];
		}

		return [];
	} catch (error) {
		return [{ message: error instanceof Error ? error.message : String(error) }];
	}
}

export function isJsonSchema(schemaSection: unknown): boolean {
	if (!schemaSection) return false;

	if (
		isJsonSchemaObject(schemaSection) &&
		typeof schemaSection.$schema === 'string' &&
		schemaSection.$schema.includes('json-schema')
	) {
		return true;
	}

	if (
		typeof schemaSection === 'object' &&
		schemaSection !== null &&
		isJsonSchemaObject(schemaSection) &&
		(schemaSection.properties ||
			schemaSection.patternProperties ||
			schemaSection.type === 'object' ||
			schemaSection.allOf ||
			schemaSection.oneOf ||
			schemaSection.anyOf ||
			schemaSection.not)
	) {
		return true;
	}

	try {
		const schemaCopy = JSON.parse(JSON.stringify(schemaSection));
		if (schemaCopy.example) delete schemaCopy.example;
		if (schemaCopy.examples) delete schemaCopy.examples;
		return jsonSchemaProblem(schemaCopy) === null;
	} catch {
		return false;
	}
}
