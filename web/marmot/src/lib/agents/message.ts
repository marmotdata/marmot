// What the agent wrote while it worked, split into the few shapes worth showing as more than text: fenced code, inline code and bold. The text came from a model that read data nobody vetted, so this never produces markup, links or images; every piece is still printed as text, only in a code block or a <code> or <strong> the page draws itself.

export type MessagePart = { text: string; code?: boolean; strong?: boolean };

export type MessageBlock =
	{ kind: 'code'; language: string; code: string } | { kind: 'text'; parts: MessagePart[] };

const FENCE = /^\s*```\s*([A-Za-z0-9_+-]*)\s*$/;

// The languages the code sample highlights; anything else is shown plain
const LANGUAGES: Record<string, string> = {
	sql: 'sql',
	sqlite: 'sql',
	postgres: 'sql',
	postgresql: 'sql',
	json: 'json'
};

/** Splits a message into text and fenced code blocks. An unclosed fence runs to the end, as Markdown readers treat it. */
export function messageBlocks(text: string): MessageBlock[] {
	const blocks: MessageBlock[] = [];
	let prose: string[] = [];
	let code: string[] | null = null;
	let language = '';

	const flushProse = () => {
		const body = prose.join('\n').trim();
		if (body) blocks.push({ kind: 'text', parts: inlineParts(body) });
		prose = [];
	};

	for (const line of text.split('\n')) {
		const fence = FENCE.exec(line);
		if (code === null && fence) {
			flushProse();
			code = [];
			language = LANGUAGES[fence[1].toLowerCase()] ?? '';
		} else if (code !== null && fence) {
			blocks.push({ kind: 'code', language, code: code.join('\n') });
			code = null;
		} else if (code !== null) {
			code.push(line);
		} else {
			prose.push(line);
		}
	}
	if (code !== null) blocks.push({ kind: 'code', language, code: code.join('\n') });
	flushProse();
	return blocks;
}

/** Inline `code` and **bold**, everything else as plain text. */
export function inlineParts(text: string): MessagePart[] {
	const parts: MessagePart[] = [];
	const pattern = /`([^`\n]+)`|\*\*([^*\n]+)\*\*/g;
	let last = 0;
	for (const match of text.matchAll(pattern)) {
		const at = match.index ?? 0;
		if (at > last) parts.push({ text: text.slice(last, at) });
		if (match[1] !== undefined) parts.push({ text: match[1], code: true });
		else parts.push({ text: match[2], strong: true });
		last = at + match[0].length;
	}
	if (last < text.length) parts.push({ text: text.slice(last) });
	return parts;
}
