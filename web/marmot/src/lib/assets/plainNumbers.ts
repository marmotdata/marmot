// Fields whose numbers name something rather than count it, told by the last word of the field. A plural counts, as in ports: 12, unless it holds a list.
const SNAKE = /(^|[_\-. ])(port|id|iid|uid|gid|vmid|version|revision|year|number|cloned_from)$/i;
const CAMEL = /[a-z](Port|Id|ID|Version|Revision|Year|Number)$/;

function namesThings(field: string, list: boolean): boolean {
	const word = list ? field.replace(/s$/i, '') : field;
	return SNAKE.test(word) || CAMEL.test(word);
}

/** Metadata as the viewer should show it: numbers that are names, such as a port, an ID or a year, are text, so they get no thousands separators. Its raw JSON, and what is copied of it, stay what the plugin sent. */
export function plainNumbers<T>(value: T, field = ''): T {
	if (typeof value !== 'object' || value === null) return value;
	const list = Array.isArray(value);
	const plain = (v: unknown, key: string) =>
		typeof v === 'number' && namesThings(key, list) ? String(v) : plainNumbers(v, key);
	const out = list
		? value.map((v) => plain(v, field))
		: Object.fromEntries(Object.entries(value).map(([key, v]) => [key, plain(v, key)]));
	return Object.defineProperty(out, 'toJSON', { value: () => value }) as T;
}
