import DOMPurify from 'dompurify';
import { Marked, type Token, type Tokens } from 'marked';

// Marmot's replies come from a model that has read catalog content written by many people, so they are rendered more strictly than user-written docs: no images, no raw HTML, and only links to Marmot's own pages.
const ALLOWED_TAGS = [
	'p',
	'br',
	'strong',
	'em',
	'code',
	'pre',
	'blockquote',
	'ul',
	'ol',
	'li',
	'a',
	'table',
	'thead',
	'tbody',
	'tr',
	'th',
	'td',
	'h3',
	'h4',
	'hr',
	'del'
];

// Raw HTML in a reply is shown as text, never parsed: the model writes markdown only
const markdown = new Marked({
	gfm: true,
	breaks: false,
	renderer: {
		html({ text }) {
			return escapeHtml(text);
		}
	}
});

function escapeHtml(text: string): string {
	return text.replace(
		/[&<>"']/g,
		(c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c] ?? c
	);
}

/**
 * Whether a link stays on this site. Browsers drop tabs and newlines from URLs and read a backslash as a slash, so "/\t/evil.com" leads elsewhere; the href is refused if it holds any of those, and otherwise kept only if it resolves to this page's own origin.
 */
export function isLocalHref(href: string, origin: string): boolean {
	if (!href.startsWith('/')) return false;
	for (const ch of href) {
		const code = ch.charCodeAt(0);
		if (code <= 0x20 || code === 0x7f || ch === '\\') return false;
	}
	try {
		return new URL(href, origin).origin === origin;
	} catch {
		return false;
	}
}

// The one other site a reply may link to: a page of Marmot's documentation, by an address with nothing but a plain path. The server keeps only the bundled pages in a stored reply and drops any query or fragment, so a link can name a page and carry nothing else.
const DOCS_HREF = /^https:\/\/marmotdata\.io\/(?:docs|resources|blog)\/[A-Za-z0-9/_.-]*$/;

/** Whether a link is to a page of Marmot's documentation. */
export function isDocsHref(href: string): boolean {
	return DOCS_HREF.test(href);
}

let purifier: ReturnType<typeof DOMPurify> | null = null;

function getPurifier() {
	if (purifier) return purifier;
	const p = DOMPurify();
	p.addHook('afterSanitizeAttributes', (node) => {
		if (node.tagName !== 'A') return;
		const href = node.getAttribute('href') ?? '';
		node.removeAttribute('target');
		node.removeAttribute('rel');
		if (isDocsHref(href)) {
			// The docs open beside Marmot, and learn nothing of the page they were opened from
			node.setAttribute('target', '_blank');
			node.setAttribute('rel', 'noopener noreferrer');
		} else if (!isLocalHref(href, window.location.origin)) {
			node.removeAttribute('href');
		}
	});
	purifier = p;
	return p;
}

function clean(html: string): string {
	return getPurifier().sanitize(html, {
		ALLOWED_TAGS,
		ALLOWED_ATTR: ['href'],
		ALLOW_DATA_ATTR: false
	}) as string;
}

const TOOLS =
	'search|fetch|get_lineage|search_knowledge|read_knowledge|list_queryable_sources|query_data|call_api|find_operation|describe_operation|navigate|show_items|discover_link|search_docs|read_docs_page|get_my_attention|draft_agent';
// The same markup the server cuts from a stored reply: a bare tool call at the start, harmony tokens, and tool or chat tags such as <show_items ...> or </assistant>
const BARE_CALL = new RegExp(`^\\s*<?(?:${TOOLS})\\b[^\\n]*\\{`);
const MARKUP = new RegExp(
	`to=functions\\.|<\\|[a-z_]*\\|?>|</?\\s*(?:${TOOLS}|assistant|user|system|tool|tools|tool_call|tool_calls|tool_use|tool_result|function|functions|function_call|function_calls|invoke|parameter|antml:[a-z_]+|im_start|im_end|start_of_turn|end_of_turn)\\b`,
	'i'
);
// A list of Marmot's own tools or operations, as ownList in internal/core/assistant/hints.go
const OWN_REMARK = '(?:[ \\t]*\\([^\\n0-9]*?\\))?';
const OWN_ITEM = `\`?(?:${TOOLS}|(?:get|post|put|patch|delete)[A-Z][A-Za-z]+)\\b\`?${OWN_REMARK}`;
const OWN_NAME = `(?:\`(?:${TOOLS})\`|(?:get_lineage|search_knowledge|read_knowledge|get_my_attention|list_queryable_sources|query_data|call_api|find_operation|describe_operation|show_items|discover_link|search_docs|read_docs_page|draft_agent)\\b)${OWN_REMARK}`;
const OWN_LIST = new RegExp(
	`(?:[ \\t]{0,4}[*_]{0,3}\\bOperations that may fit:|(?:^|\\n{1,3})[ \\t>*_-]{0,8}(?:Tools?|Query) used[ \\t*_]*:)[\\s*_•-]*(?:${OWN_NAME}|${OWN_ITEM} \\(tool\\)[^\\n0-9]*)(?:(?:,| and|, and)[ \\t]*${OWN_ITEM})*[ \\t.*_]*$(?:\\n[ \\t]*[-*•][ \\t]+${OWN_ITEM}[ \\t.]*$)*`,
	'gm'
);
// A tag still being written at the end of a stream, which may turn out to be markup
const PARTIAL_TAG = /<[^<>\s]*$/;

/** A streaming reply without tool-call or chat markup a model wrote as text: it is cut where the markup starts, as the stored reply will be. */
export function withoutLeaks(text: string): string {
	if (BARE_CALL.test(text)) return '';
	const at = text.search(MARKUP);
	const cut = at < 0 ? text : text.slice(0, at);
	// Someone who asks which tools were used gets the list
	return (cut.replace(OWN_LIST, '').trim() || cut).replace(PARTIAL_TAG, '').trimEnd();
}

// What may lead a line that only says to navigate somewhere, as internal/core/assistant/wordednav.go reads one: list and quote marks, emphasis and a link's opening bracket
const NAVIGATE_LEAD = /^[\s>*_\u2022-]*\[?[\s*_]*/;
const NAVIGATE_WORDS = 'navigate to ';
/** The line the other way round, "Create a key → navigate", or still being written up to some of navigate's letters. */
const ARROW_NAVIGATE =
	/(?:→|->|⇒)[\s*_]*(?:n(?:a(?:v(?:i(?:g(?:a(?:t(?:e)?)?)?)?)?)?)?)?[\s.*_]*$/i;

/**
 * A streaming reply without its last line when that line only says to navigate somewhere, or is still being written and may: the stored reply
 * turns such a line into a button to the page (internal/core/assistant/wordednav.go), so the words would show only while it streams.
 * Held to the same lines as the server by internal/core/assistant/testdata/navigate_lines.json.
 */
export function withoutNavigateLine(text: string): string {
	const trimmed = text.trimEnd();
	const cut = trimmed.lastIndexOf('\n');
	const last = trimmed
		.slice(cut + 1)
		.replace(NAVIGATE_LEAD, '')
		.replace(/\s+/g, ' ')
		.toLowerCase();
	const named = last.startsWith(NAVIGATE_WORDS) || NAVIGATE_WORDS.startsWith(last);
	if (!last || !(named || ARROW_NAVIGATE.test(last))) return text;
	return trimmed.slice(0, cut + 1).trimEnd();
}

// gpt-oss writes a narrow no-break space after a list's dash or number, as in "-\u202f[MCP server](…)", and markdown needs a plain space or tab there, so the list showed as a line of text starting with a dash
const MARKER_SPACE =
	/^([ \t]*(?:[-*+]|\d{1,9}[.)]|#{1,6}|>))[\u00a0\u2000-\u200a\u202f\u205f\u3000]+/gm;

/** A reply's markdown with a no-break or other wide space after a line's list, heading or quote marker made a plain one, so the marker reads as one. */
export function markdownSource(text: string): string {
	return text.replace(MARKER_SPACE, '$1 ');
}

/** Turns a reply's markdown into HTML safe to show. */
export function renderReply(source: string): string {
	return clean(markdown.parse(markdownSource(source), { async: false }) as string);
}

/** A part of a reply: prose, or a link to a Marmot page shown as a button. */
export type ReplyPart = { html: string } | { href: string; label: string };

/** The page a paragraph links to when the paragraph is that one link and nothing else, as a model writes instead of offering a button. Only links to this site's own pages, which the server has already checked are real pages. */
function loneLink(token: Token, origin: string): { href: string; label: string } | null {
	if (token.type !== 'paragraph') return null;
	const inner = ((token as Tokens.Paragraph).tokens ?? []).filter(
		(t) => !(t.type === 'text' && t.raw.trim() === '')
	);
	if (inner.length !== 1 || inner[0].type !== 'link') return null;
	const link = inner[0] as Tokens.Link;
	const label = link.text.replace(/[*_`]/g, '').trim();
	if (!label || !isLocalHref(link.href, origin)) return null;
	return { href: link.href, label };
}

/** Splits a finished reply into prose and buttons: a paragraph that is only a link to a Marmot page reads as a button, as one offered with navigate does. */
export function renderReplyParts(source: string): ReplyPart[] {
	const tokens = markdown.lexer(markdownSource(source));
	const parts: ReplyPart[] = [];
	let prose: Token[] = [];
	const flush = () => {
		if (prose.length === 0) return;
		const html = clean(markdown.parser(Object.assign(prose, { links: tokens.links })));
		if (html.trim()) parts.push({ html });
		prose = [];
	};
	for (const token of tokens) {
		const link = loneLink(token, window.location.origin);
		if (link) {
			flush();
			parts.push(link);
		} else prose.push(token);
	}
	flush();
	return parts;
}

// One page however a link to it is written: the path alone, unescaped, in lower case and without a trailing slash
function pageKey(href: string): string {
	const path = href.split(/[?#]/)[0];
	let decoded = path;
	try {
		decoded = decodeURIComponent(path);
	} catch {
		// Not escaped as a URL: compared as written
	}
	return decoded.toLocaleLowerCase().replace(/\/+$/, '');
}

/** A reply without the paragraphs that are only a link to a page a row or button under it already opens, so the same page is never offered twice. */
export function withoutLinksTo(source: string, hrefs: string[]): string {
	const pages = new Set(hrefs.filter(Boolean).map(pageKey));
	if (pages.size === 0) return source;
	const tokens = markdown.lexer(source);
	const kept = tokens.filter((token) => {
		const link = loneLink(token, window.location.origin);
		return !link || !pages.has(pageKey(link.href));
	});
	if (kept.length === tokens.length) return source;
	return kept
		.map((t) => t.raw)
		.join('')
		.trim();
}
