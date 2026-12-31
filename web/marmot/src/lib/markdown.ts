import { marked } from 'marked';
import { escapeHtml } from '#lib/sanitize.ts';

/** Turns markdown into HTML that still has to be sanitised. With `rawHtml` off, HTML in the source is shown as typed, so a placeholder such as `<country>` in a plain-text description is not dropped as an unknown tag. */
export function markdownToHtml(content: string, { rawHtml = true } = {}): string {
	const renderer = new marked.Renderer();
	if (!rawHtml) renderer.html = ({ text }) => escapeHtml(text);
	return marked.parse(content, { async: false, breaks: true, gfm: true, renderer });
}
