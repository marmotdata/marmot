<script lang="ts">
	import { onMount } from 'svelte';
	import DocEditor from './DocEditor.svelte';
	import SourceTexts from './SourceTexts.svelte';
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatDate } from '#lib/utils/index.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import type { Page, PageTree, EntityType } from '#lib/docs/types.ts';
	import { marked } from 'marked';
	import { common, createLowlight } from 'lowlight';
	import { toHtml } from 'hast-util-to-html';
	import { escapeHtml, sanitizeHtml } from '#lib/sanitize.ts';
	// The picker fetches its emoji list at runtime; Marmot's CSP only allows its own origin, so the list ships with the app instead of coming from a CDN
	import emojiDataUrl from 'emoji-picker-element-data/en/emojibase/data.json?url';
	import { deferDocImages, docImages } from '#lib/docs/images.ts';
	import '@marmotdata/elements/tree.js';
	import type {
		MmTreeActionDetail,
		MmTreeSelectDetail,
		TreeNode
	} from '@marmotdata/elements/classes/tree.js';
	import type { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';

	const lowlight = createLowlight(common);

	// Documentation pages for an asset or a data product: a page tree beside the selected page, edited in place.
	let {
		entityType,
		entityId,
		hideTitle = '',
		tabs = false
	}: {
		entityType: EntityType;
		entityId: string;
		/** A page title not to repeat as a heading, such as the knowledge entry's own name when its first page shares it. */
		hideTitle?: string;
		/** Shows pages as tabs above the text instead of a tree beside it, and no tabs at all for a single page, so a write-up keeps the same full-width layout however many pages it has. */
		tabs?: boolean;
	} = $props();

	// Whether a source holds a text of this, which then stands in for the note that nobody has written one.
	let sourced = $state(false);
	let pageTree = $state<PageTree | null>(null);
	let single = $derived(tabs);
	// Pages in tree order, for the tab row.
	let flatPages = $derived.by(() => {
		const out: Page[] = [];
		const walk = (pages: Page[]) => {
			for (const p of pages) {
				out.push(p);
				if (p.children?.length) walk(p.children);
			}
		};
		walk(pageTree?.pages ?? []);
		return out;
	});
	let selectedPage = $state<Page | null>(null);
	let isLoading = $state(true);
	let loadError = $state<string | null>(null);
	let isSaving = $state(false);
	let isEditing = $state(false);
	let editedContent = $state('');
	let editedTitle = $state('');
	let editedEmoji = $state<string | null>(null);

	let pageToDelete = $state<Page | null>(null);
	let deleteDialog = $state<MmConfirmDialog>();
	let showEmojiPicker = $state(false);
	let emojiPickerElement = $state<HTMLElement | null>(null);
	let expandedIds = $state<string[]>([]);
	// Naming a page in place: a new page (under parentId) or the selected one being renamed. A page is named before it exists, so there is never an "Untitled" page to clean up.
	let naming = $state<{ mode: 'add' | 'rename'; parentId: string | null } | null>(null);
	let nameDraft = $state('');
	let namingBusy = $state(false);
	let nameField = $state<HTMLElement>();

	$effect(() => {
		if (naming && nameField) nameField.focus();
	});

	const canEdit = $derived(auth.hasPermission('assets', 'manage'));

	$effect(() => {
		const el = emojiPickerElement;
		if (!el) return;
		const handler = (event: Event) => {
			editedEmoji = (event as CustomEvent).detail.unicode;
			showEmojiPicker = false;
		};
		el.addEventListener('emoji-click', handler);
		return () => el.removeEventListener('emoji-click', handler);
	});

	$effect(() => {
		if (showEmojiPicker) import('emoji-picker-element');
	});

	onMount(() => {
		loadPageTree();
	});

	function findPageById(pages: Page[], id: string): Page | null {
		for (const p of pages) {
			if (p.id === id) return p;
			if (p.children?.length) {
				const found = findPageById(p.children, id);
				if (found) return found;
			}
		}
		return null;
	}

	function parentIds(pages: Page[]): string[] {
		return pages.flatMap((p) => (p.children?.length ? [p.id, ...parentIds(p.children)] : []));
	}

	function toNodes(pages: Page[]): TreeNode[] {
		return pages.map((p) => ({
			id: p.id,
			label: p.emoji ? `${p.emoji} ${p.title}` : p.title,
			icon: 'article',
			data: p,
			children: p.children?.length ? toNodes(p.children) : undefined
		}));
	}

	let nodes = $derived(pageTree ? toNodes(pageTree.pages) : []);
	let treeActions = $derived(
		canEdit
			? [
					{ id: 'add', label: m.docs_add_subpage_title(), icon: 'note-add' },
					{ id: 'delete', label: m.asset_page_docs_delete_page(), icon: 'delete' }
				]
			: []
	);

	async function loadPageTree() {
		isLoading = true;
		loadError = null;
		try {
			const response = await fetchApi(
				`/docs/entity/${entityType}/pages?entity_id=${encodeURIComponent(entityId)}`
			);
			if (!response.ok) throw new Error(m.docs_load_error());
			const tree: PageTree = await response.json();
			pageTree = tree;
			expandedIds = [...new Set([...expandedIds, ...parentIds(tree.pages)])];

			const pageId = new URLSearchParams(window.location.search).get('page');
			if (pageId && tree.pages.length > 0) {
				const target = findPageById(tree.pages, pageId);
				if (target) {
					await selectPage(target);
					return;
				}
			}
			if (!selectedPage && tree.pages.length > 0) {
				await selectPage(tree.pages[0]);
			}
		} catch (err) {
			loadError = err instanceof Error ? err.message : m.docs_load_error();
		} finally {
			isLoading = false;
		}
	}

	async function selectPage(target: Page) {
		if (isEditing && selectedPage && selectedPage.id !== target.id) {
			if (confirm(m.docs_unsaved_changes_confirm())) await saveContent();
		}
		try {
			const response = await fetchApi(`/docs/pages/${target.id}`);
			if (!response.ok) throw new Error('Failed to load page');
			const loaded: Page = await response.json();
			selectedPage = loaded;
			isEditing = false;
			editedContent = loaded.content || '';
			editedTitle = loaded.title;
			editedEmoji = loaded.emoji;
			const url = new URL(window.location.href);
			url.searchParams.set('page', target.id);
			window.history.replaceState(history.state, '', url.toString());
		} catch (err) {
			console.error('Failed to load page:', err);
		}
	}

	async function createPage(parentId: string | null, title: string) {
		try {
			const response = await fetchApi(
				`/docs/entity/${entityType}/pages?entity_id=${encodeURIComponent(entityId)}`,
				{
					method: 'POST',
					body: JSON.stringify({ parent_id: parentId, title, content: '' })
				}
			);
			if (!response.ok) throw new Error('Failed to create page');
			const newPage = await response.json();
			if (parentId) expandedIds = [...new Set([...expandedIds, parentId])];
			await loadPageTree();
			await selectPage(newPage);
			isEditing = true;
		} catch (err) {
			console.error('Failed to create page:', err);
			toasts.error(m.docs_add_page_error());
		}
	}

	function startNaming(mode: 'add' | 'rename', parentId: string | null = null) {
		naming = { mode, parentId };
		nameDraft = mode === 'rename' ? (selectedPage?.title ?? '') : '';
	}

	async function submitName() {
		const title = nameDraft.trim();
		if (!naming || !title) return;
		namingBusy = true;
		try {
			if (naming.mode === 'add') await createPage(naming.parentId, title);
			else await renamePage(title);
			naming = null;
		} finally {
			namingBusy = false;
		}
	}

	async function renamePage(title: string) {
		if (!selectedPage) return;
		const res = await fetchApi(`/docs/pages/${selectedPage.id}`, {
			method: 'PUT',
			body: JSON.stringify({
				title,
				emoji: selectedPage.emoji,
				content: selectedPage.content ?? ''
			})
		});
		if (!res.ok) {
			toasts.error(m.docs_rename_page_error());
			return;
		}
		selectedPage = await res.json();
		await loadPageTree();
	}

	// The siblings a page can swap places with. In tabs the first page is the write-up's overview, so it stays first.
	function siblingsOf(p: Page): Page[] {
		const all = p.parent_id
			? (findPageById(pageTree?.pages ?? [], p.parent_id)?.children ?? [])
			: (pageTree?.pages ?? []);
		return [...all].sort((a, b) => a.position - b.position);
	}

	function isOverview(p: Page | null): boolean {
		return single && !!p && flatPages[0]?.id === p.id;
	}

	let moveTargets = $derived.by(() => {
		const p = selectedPage;
		if (!p || isOverview(p)) return { before: null, after: null };
		const sibs = siblingsOf(p);
		const i = sibs.findIndex((s) => s.id === p.id);
		const before = sibs[i - 1] ?? null;
		return {
			before: before && !isOverview(before) ? before : null,
			after: sibs[i + 1] ?? null
		};
	});

	async function movePage(direction: 'before' | 'after') {
		const p = selectedPage;
		const other = moveTargets[direction];
		if (!p || !other) return;
		const res = await fetchApi(`/docs/pages/${p.id}/move`, {
			method: 'PUT',
			body: JSON.stringify({
				parent_id: p.parent_id,
				position: direction === 'before' ? other.position : other.position + 1
			})
		});
		if (!res.ok) toasts.error(m.docs_move_page_error());
		await loadPageTree();
	}

	function onPageAction(e: CustomEvent<{ value: string }>) {
		const v = e.detail.value;
		if (v === 'rename') startNaming('rename');
		if (v === 'move-before') movePage('before');
		if (v === 'move-after') movePage('after');
		if (v === 'delete' && selectedPage) {
			pageToDelete = selectedPage;
			deleteDialog?.show();
		}
	}

	function startEditing() {
		editedContent = selectedPage?.content || '';
		editedTitle = selectedPage?.title || '';
		editedEmoji = selectedPage?.emoji || null;
		isEditing = true;
	}

	function cancelEditing() {
		startEditing();
		isEditing = false;
		showEmojiPicker = false;
	}

	async function saveContent() {
		if (!selectedPage) return;
		isSaving = true;
		try {
			const response = await fetchApi(`/docs/pages/${selectedPage.id}`, {
				method: 'PUT',
				body: JSON.stringify({
					title: editedTitle.trim() || m.docs_untitled_page(),
					emoji: editedEmoji,
					content: editedContent
				})
			});
			if (!response.ok) throw new Error('Failed to save page');
			selectedPage = await response.json();
			isEditing = false;
			showEmojiPicker = false;
			await loadPageTree();
		} catch (err) {
			console.error('Failed to save page:', err);
		} finally {
			isSaving = false;
		}
	}

	async function deletePage() {
		const target = pageToDelete;
		if (!target) return;
		try {
			const response = await fetchApi(`/docs/pages/${target.id}`, { method: 'DELETE' });
			if (!response.ok) throw new Error(m.docs_delete_page_error());
			if (selectedPage?.id === target.id) selectedPage = null;
			pageToDelete = null;
			await loadPageTree();
			if (!selectedPage && pageTree && pageTree.pages.length > 0) {
				await selectPage(pageTree.pages[0]);
			}
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.docs_delete_page_error());
		}
	}

	function onTreeSelect(e: CustomEvent<MmTreeSelectDetail>) {
		const p = e.detail.node.data as Page | undefined;
		if (p && p.id !== selectedPage?.id) selectPage(p);
	}

	function onTreeAction(e: CustomEvent<MmTreeActionDetail>) {
		const p = e.detail.node.data as Page | undefined;
		if (!p) return;
		if (e.detail.action === 'add') startNaming('add', p.id);
		if (e.detail.action === 'delete') {
			pageToDelete = p;
			deleteDialog?.show();
		}
	}

	function preprocessMentions(markdown: string): string {
		// Mentions are stored as markdown links: [@Label](mention:type:id)
		// The label and id are written by whoever edits the page, so they are escaped and the id must look like one before either goes into HTML
		return markdown.replace(
			/\[@([^\]]+)\]\(mention:(user|team):([A-Za-z0-9_-]+)\)/g,
			(_match, label, mentionType, id) => {
				const cls = mentionType === 'team' ? 'mention mention-team' : 'mention mention-user';
				const text = `@${escapeHtml(label)}`;
				if (mentionType === 'team') {
					return `<a href="/settings/teams/${encodeURIComponent(id)}" class="${cls}">${text}</a>`;
				}
				return `<span class="${cls}">${text}</span>`;
			}
		);
	}

	function renderMarkdown(content: string): string {
		const renderer = new marked.Renderer();
		renderer.code = function ({ text, lang }: { text: string; lang?: string }) {
			const language = lang && lowlight.registered(lang) ? lang : 'plaintext';
			try {
				const highlighted = toHtml(lowlight.highlight(language, text));
				return `<pre><code class="hljs language-${language}">${highlighted}</code></pre>`;
			} catch {
				return `<pre><code class="language-${language}">${escapeHtml(text)}</code></pre>`;
			}
		};
		return deferDocImages(
			sanitizeHtml(marked(preprocessMentions(content), { renderer }) as string)
		);
	}
</script>

{#snippet nameForm()}
	{#if naming}
		<form
			class="mm-cluster name-form"
			onsubmit={(e) => {
				e.preventDefault();
				submitName();
			}}
		>
			<mm-text-field
				label={naming.mode === 'add' ? m.docs_new_page_title_label() : m.docs_rename_page_label()}
				value={nameDraft}
				required
				bind:this={nameField}
				style="flex: 1; min-inline-size: 12rem"
				onmm-input={(e: CustomEvent<{ value: string }>) => (nameDraft = e.detail.value)}
				onkeydown={(e: KeyboardEvent) => e.key === 'Escape' && (naming = null)}
			></mm-text-field>
			<mm-button disabled={namingBusy} onclick={() => (naming = null)}>
				{m.common_cancel()}
			</mm-button>
			<mm-button
				variant="secondary"
				type="submit"
				loading={namingBusy}
				disabled={!nameDraft.trim()}
			>
				{naming.mode === 'add' ? m.docs_add_page() : m.docs_rename_page()}
			</mm-button>
		</form>
	{/if}
{/snippet}

{#if isLoading && !pageTree}
	<mm-skeleton count={6}></mm-skeleton>
{:else if loadError}
	<mm-callout tone="danger" heading={loadError}>
		<mm-button slot="actions" size="sm" variant="secondary" icon="refresh" onclick={loadPageTree}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{:else if pageTree && pageTree.pages.length === 0 && naming}
	{@render nameForm()}
{:else if pageTree && pageTree.pages.length === 0 && sourced}
	{#if canEdit}
		<div>
			<mm-button variant="ghost" size="sm" icon="note-add" onclick={() => startNaming('add')}>
				{m.docs_add_page()}
			</mm-button>
		</div>
	{/if}
{:else if pageTree && pageTree.pages.length === 0}
	<mm-empty-state
		heading={m.docs_no_documentation_yet()}
		description={canEdit ? m.asset_page_docs_empty_body_manage() : m.asset_page_docs_empty_body()}
		seed={4}
	>
		{#if canEdit}
			<mm-button
				slot="action"
				variant="secondary"
				icon="note-add"
				onclick={() => startNaming('add')}
			>
				{m.asset_page_docs_write_first()}
			</mm-button>
		{/if}
	</mm-empty-state>
{:else}
	<div class="docs" class:single>
		<div class="mm-stack tree" style="--mm-gap: var(--space-2); align-items: flex-start">
			<mm-tree
				label={m.asset_page_docs_tree_label()}
				selection="single"
				style="--mm-tree-height: 60vh; inline-size: 100%"
				{nodes}
				{expandedIds}
				selectedIds={selectedPage ? [selectedPage.id] : []}
				actions={treeActions}
				onmm-select={onTreeSelect}
				onmm-action={onTreeAction}
				onmm-expand={(e: CustomEvent<{ node: TreeNode; expanded: boolean }>) =>
					(expandedIds = e.detail.expanded
						? [...expandedIds, e.detail.node.id]
						: expandedIds.filter((id) => id !== e.detail.node.id))}
			></mm-tree>
			{#if canEdit}
				<mm-button variant="ghost" size="sm" icon="note-add" onclick={() => startNaming('add')}>
					{m.docs_add_page()}
				</mm-button>
			{/if}
		</div>

		<article class="mm-stack" style="--mm-gap: var(--space-4); min-width: 0">
			{#if single && flatPages.length > 1}
				<mm-tabs
					label={m.asset_page_docs_tree_label()}
					value={selectedPage?.id ?? ''}
					onmm-tab-change={(e: CustomEvent<{ value: string }>) => {
						const p = flatPages.find((x) => x.id === e.detail.value);
						if (p && p.id !== selectedPage?.id) selectPage(p);
					}}
				>
					{#each flatPages as p (p.id)}
						<mm-tab value={p.id}>{p.title === hideTitle ? m.docs_overview_tab() : p.title}</mm-tab>
					{/each}
				</mm-tabs>
			{/if}
			{#if !selectedPage}
				<mm-text variant="dense" tone="secondary">{m.docs_select_page_hint()}</mm-text>
			{:else if isEditing}
				<div class="mm-cluster" style="--mm-gap: var(--space-2); align-items: flex-end">
					<div class="emoji">
						<mm-button
							variant="ghost"
							icon={editedEmoji ? undefined : 'add'}
							label={editedEmoji ? m.docs_change_emoji_title() : undefined}
							expanded={showEmojiPicker}
							onclick={() => (showEmojiPicker = !showEmojiPicker)}
						>
							{editedEmoji || m.asset_page_docs_add_emoji()}
						</mm-button>
						{#if showEmojiPicker}
							<div class="emoji-panel">
								<emoji-picker bind:this={emojiPickerElement} data-source={emojiDataUrl}
								></emoji-picker>
								<div class="mm-cluster mm-cluster--between" style="padding: var(--space-2)">
									<mm-button
										variant="ghost"
										size="sm"
										onclick={() => {
											editedEmoji = null;
											showEmojiPicker = false;
										}}
									>
										{m.docs_remove_emoji()}
									</mm-button>
									<mm-button variant="ghost" size="sm" onclick={() => (showEmojiPicker = false)}>
										{m.common_close()}
									</mm-button>
								</div>
							</div>
						{/if}
					</div>
					<mm-text-field
						label={m.docs_page_title_placeholder()}
						hide-label
						value={editedTitle}
						placeholder={m.docs_page_title_placeholder()}
						style="flex: 1; min-inline-size: 12rem"
						onmm-input={(e: CustomEvent<{ value: string }>) => (editedTitle = e.detail.value)}
					></mm-text-field>
					<mm-button variant="ghost" disabled={isSaving} onclick={cancelEditing}>
						{m.common_cancel()}
					</mm-button>
					<mm-button variant="primary" loading={isSaving} onclick={saveContent}>
						{m.asset_page_docs_save_page()}
					</mm-button>
				</div>
				<DocEditor
					bind:value={editedContent}
					pageId={selectedPage.id}
					placeholder={m.docs_start_writing_placeholder()}
					disabled={isSaving}
				/>
			{:else}
				<div class="mm-cluster mm-cluster--between">
					<mm-text variant="caption" tone="secondary">
						{m.docs_updated_at({ date: formatDate(selectedPage.updated_at) })}
					</mm-text>
					{#if canEdit}
						<div class="mm-cluster" style="--mm-gap: var(--space-2)">
							{#if single}
								<mm-button
									variant="ghost"
									size="sm"
									icon="note-add"
									onclick={() => startNaming('add')}
								>
									{m.docs_add_page()}
								</mm-button>
							{/if}
							{#if selectedPage.content}
								<mm-button variant="secondary" size="sm" icon="edit" onclick={startEditing}>
									{m.asset_page_docs_edit_page()}
								</mm-button>
							{/if}
							<mm-menu-button
								size="sm"
								variant="ghost"
								icon="more-horiz"
								icon-only
								label={m.docs_page_options({ title: selectedPage.title })}
							>
								<mm-menu
									label={m.docs_page_options({ title: selectedPage.title })}
									onmm-select={onPageAction}
								>
									<mm-menu-item value="rename" icon="edit">{m.docs_rename_page()}</mm-menu-item>
									{#if moveTargets.before}
										<mm-menu-item value="move-before" icon="arrow-back">
											{single ? m.docs_move_page_left() : m.docs_move_page_up()}
										</mm-menu-item>
									{/if}
									{#if moveTargets.after}
										<mm-menu-item value="move-after" icon="arrow-forward">
											{single ? m.docs_move_page_right() : m.docs_move_page_down()}
										</mm-menu-item>
									{/if}
									{#if !isOverview(selectedPage)}
										<mm-menu-separator></mm-menu-separator>
										<mm-menu-item value="delete" icon="delete" danger>
											{m.asset_page_docs_delete_page()}
										</mm-menu-item>
									{/if}
								</mm-menu>
							</mm-menu-button>
						</div>
					{/if}
				</div>
				{@render nameForm()}
				<div class="mm-prose doc-content" use:docImages>
					{#if !hideTitle || selectedPage.title !== hideTitle || selectedPage.emoji}
						<h1>
							{#if selectedPage.emoji}<span aria-hidden="true">{selectedPage.emoji}</span>
							{/if}{selectedPage.title}
						</h1>
					{/if}
					{#if selectedPage.content}
						<!-- eslint-disable-next-line svelte/no-at-html-tags -- sanitized via DOMPurify in renderMarkdown() -->
						{@html renderMarkdown(selectedPage.content)}
					{:else if canEdit}
						<div class="write">
							<mm-button variant="secondary" icon="edit" onclick={startEditing}>
								{m.docs_write_page()}
							</mm-button>
						</div>
					{:else}
						<p class="empty">{m.docs_page_empty()}</p>
					{/if}
				</div>
			{/if}
		</article>
	</div>
{/if}

{#if entityType === 'asset'}
	<div class="sourced">
		<SourceTexts mrn={entityId} bind:found={sourced} />
	</div>
{/if}

<mm-confirm-dialog
	bind:this={deleteDialog}
	heading={m.asset_page_docs_delete_heading({ title: pageToDelete?.title ?? '' })}
	body={m.asset_page_docs_delete_body()}
	confirm-label={m.asset_page_docs_delete_page()}
	onmm-confirm={deletePage}
	onmm-close={() => (pageToDelete = null)}
></mm-confirm-dialog>

<style>
	.sourced:not(:empty) {
		margin-block-start: var(--space-6);
	}
	.docs {
		display: grid;
		grid-template-columns: 13rem minmax(0, 1fr);
		gap: var(--space-6);
		align-items: start;
	}
	@container (max-width: 720px) {
		.docs {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.docs.single {
		grid-template-columns: minmax(0, 1fr);
	}
	.docs.single .tree {
		display: none;
	}
	/* The app's reset strips list markers, and without them a list in a write-up reads as loose sentences. */
	.doc-content :global(ul) {
		list-style: disc;
	}
	.doc-content :global(ol) {
		list-style: decimal;
	}
	.doc-content :global(li::marker) {
		color: var(--mm-text-2);
	}
	.doc-content > :global(:first-child),
	.doc-content > :global(h1 + *) {
		margin-block-start: 0;
	}
	.emoji {
		position: relative;
	}
	.emoji-panel {
		position: absolute;
		inset-block-start: calc(100% + var(--space-1));
		inset-inline-start: 0;
		z-index: var(--mm-z-popover, 50);
		background: var(--mm-raised);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-md);
		box-shadow: var(--shadow-float);
		overflow: hidden;
	}
	.emoji-panel :global(emoji-picker) {
		--background: var(--mm-raised);
		--border-color: var(--mm-rule);
		--indicator-color: var(--mm-text);
		--input-border-color: var(--mm-control-border);
		--input-font-color: var(--mm-text);
		--input-placeholder-color: var(--mm-text-2);
		--outline-color: var(--mm-text);
		--category-font-color: var(--mm-text-2);
		--button-active-background: var(--mm-selected);
		--button-hover-background: var(--mm-selected);
	}
	.name-form {
		--mm-gap: var(--space-2);
		align-items: flex-end;
	}
	.write {
		padding-block: var(--space-6);
		border: 1px dashed var(--mm-rule);
		border-radius: var(--radius-md);
		display: flex;
		justify-content: center;
	}
	.doc-content .empty {
		color: var(--mm-text-2);
	}
	.doc-content :global(code:not(pre code)) {
		background: var(--mm-sunken);
		font: var(--text-mono);
		padding: 0 var(--space-1);
		border-radius: var(--radius-sm);
	}
	.doc-content :global(.hljs-comment),
	.doc-content :global(.hljs-quote) {
		color: var(--mm-syn-comment);
		font-style: italic;
	}
	.doc-content :global(.hljs-keyword),
	.doc-content :global(.hljs-selector-tag),
	.doc-content :global(.hljs-built_in),
	.doc-content :global(.hljs-meta) {
		color: var(--mm-syn-keyword);
	}
	.doc-content :global(.hljs-string),
	.doc-content :global(.hljs-regexp),
	.doc-content :global(.hljs-addition) {
		color: var(--mm-syn-string);
	}
	.doc-content :global(.hljs-number),
	.doc-content :global(.hljs-literal),
	.doc-content :global(.hljs-symbol) {
		color: var(--mm-syn-number);
	}
	.doc-content :global(.hljs-title),
	.doc-content :global(.hljs-section),
	.doc-content :global(.hljs-name),
	.doc-content :global(.hljs-attr),
	.doc-content :global(.hljs-attribute),
	.doc-content :global(.hljs-type) {
		color: var(--mm-syn-function);
	}
	.doc-content :global(.mention) {
		background: var(--mm-info-soft);
		color: var(--mm-text);
		padding: 0 var(--space-1);
		border-radius: var(--radius-sm);
		text-decoration: none;
	}
	.doc-content :global(a.mention:hover) {
		text-decoration: underline;
	}
</style>
