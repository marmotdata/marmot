// Fields whose numbers name something rather than count it, told by the last word of the field. A plural counts, as in ports: 12, unless it holds a list.
const SNAKE = /(^|[_\-. ])(port|id|iid|uid|gid|vmid|version|revision|year|number|cloned_from)$/i;
const CAMEL = /[a-z](Port|Id|ID|Version|Revision|Year|Number)$/;
// Fields that hold a moment or a length of time, which their value tells apart: no pipeline retains or takes thirty years.
const TIME =
	/(^|[_\-. ])(at|time|timestamp|date|ms|millis|created|updated|modified)$|[a-z](At|Time|Timestamp|Date|Ms|Millis)$/;
const MILLIS = /(^|[_\-. ])(ms|millis)$|[a-z](Ms|Millis)$/;
const FROM = Date.UTC(2000, 0);
const TO = Date.UTC(2100, 0);

// The moment a number stands for, in milliseconds or seconds since 1970, or null when it is a length of time or anything else.
function moment(field: string, value: number): string | null {
	if (!TIME.test(field)) return null;
	const ms = value < FROM && !MILLIS.test(field) ? value * 1000 : value;
	return ms >= FROM && ms < TO ? new Date(ms).toISOString() : null;
}

function namesThings(field: string, list: boolean): boolean {
	const word = list ? field.replace(/s$/i, '') : field;
	return SNAKE.test(word) || CAMEL.test(word);
}

/** Metadata as the viewer should show it: numbers that are names, such as a port, an ID or a year, are text, so they get no thousands separators, and moments are ISO text, which it writes as a date and time. Its raw JSON stays what the plugin sent, and so does what is copied of it, except that a moment is copied as ISO text. */
export function plainNumbers<T>(value: T, field = ''): T {
	if (typeof value !== 'object' || value === null) return value;
	const list = Array.isArray(value);
	const plain = (v: unknown, key: string) => {
		if (typeof v !== 'number') return plainNumbers(v, key);
		return namesThings(key, list) ? String(v) : (moment(key, v) ?? v);
	};
	const out = list
		? value.map((v) => plain(v, field))
		: Object.fromEntries(Object.entries(value).map(([key, v]) => [key, plain(v, key)]));
	return Object.defineProperty(out, 'toJSON', { value: () => value }) as T;
}
