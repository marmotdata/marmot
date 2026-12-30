<script lang="ts">
	import { marked } from 'marked';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { escapeHtml, isWebUrl, sanitizeHtml } from '#lib/sanitize.ts';
	import { formatDate } from '#lib/utils/index.ts';

	// What an asset's sources hold of it, such as a wiki page or a README, to read only. Marmot can't change these, so each links to where it is kept.
	interface SourceText {
		source: string;
		name: string;
		content: string;
		url?: string;
		read_at?: string;
		changed_at?: string;
		updated_at: string;
		limited?: boolean;
		limited_reason?: string;
	}

	let { mrn, found = $bindable(false) }: { mrn: string; found?: boolean } = $props();

	let texts = $state<SourceText[]>([]);
	let failed = $state(false);

	async function load(of: string) {
		failed = false;
		try {
			const response = await fetchApi(`/assets/documentation?mrn=${encodeURIComponent(of)}`);
			if (!response.ok && response.status !== 404) throw new Error(String(response.status));
			const got: SourceText[] = response.ok ? await response.json() : [];
			if (of !== mrn) return;
			texts = got.filter((t) => t.content.trim());
		} catch {
			if (of !== mrn) return;
			texts = [];
			failed = true;
		}
		found = texts.length > 0;
	}

	$effect(() => {
		texts = [];
		found = false;
		load(mrn);
	});

	function render(content: string): string {
		const renderer = new marked.Renderer();
		// A picture or a path in it is kept at the source, so here only its words are of use
		renderer.image = ({ text }) => escapeHtml(text);
		renderer.link = function ({ href, tokens }) {
			const text = this.parser.parseInline(tokens);
			return /^https?:/i.test(href) ? `<a href="${escapeHtml(href)}">${text}</a>` : text;
		};
		return sanitizeHtml(marked(content, { renderer }) as string);
	}

	function dates(t: SourceText): string {
		if (!t.source.startsWith('run:'))
			return m.asset_page_docs_source_added({ date: formatDate(t.updated_at) });
		return [
			t.changed_at && m.asset_page_docs_source_changed({ date: formatDate(t.changed_at) }),
			t.read_at && m.asset_page_docs_source_read({ date: formatDate(t.read_at) })
		]
			.filter(Boolean)
			.join(' · ');
	}
</script>

{#if failed}
	<mm-callout tone="danger" heading={m.asset_page_docs_source_failed()}>
		<mm-button
			slot="actions"
			size="sm"
			variant="secondary"
			icon="refresh"
			onclick={() => load(mrn)}
		>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{/if}
{#each texts as t (t.source)}
	<mm-section heading={m.asset_page_docs_source_heading({ name: t.name })}>
		{#if isWebUrl(t.url)}
			<mm-button
				slot="actions"
				size="sm"
				variant="secondary"
				icon="open-in-new"
				href={t.url}
				target="_blank"
				rel="noopener noreferrer"
			>
				{m.asset_page_docs_source_open({ name: t.name })}
			</mm-button>
		{/if}
		<div class="mm-stack" style="--mm-gap: var(--space-4); min-width: 0">
			{#if t.limited}
				<mm-text variant="dense" tone="secondary">
					{t.limited_reason
						? m.asset_page_docs_source_limited_reason({ name: t.name, reason: t.limited_reason })
						: m.asset_page_docs_source_limited_body({ name: t.name })}
				</mm-text>
			{:else}
				{#if dates(t)}
					<mm-text variant="dense" tone="secondary">{dates(t)}</mm-text>
				{/if}
				<div class="mm-prose text">
					<!-- eslint-disable-next-line svelte/no-at-html-tags -- sanitized via DOMPurify in render() -->
					{@html render(t.content)}
				</div>
			{/if}
		</div>
	</mm-section>
{/each}

<style>
	.text {
		overflow-wrap: anywhere;
	}
	/* The app's reset strips list markers */
	.text :global(ul) {
		list-style: disc;
	}
	.text :global(ol) {
		list-style: decimal;
	}
	.text > :global(:first-child) {
		margin-block-start: 0;
	}
</style>
