<script lang="ts">
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/icons/define.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { pageContext } from '#lib/assistant/pageContext.ts';
	import {
		addedSuggestions,
		todaysQuestions,
		type AskSuggestion
	} from '#lib/assistant/registry.ts';
	import { isNoModelReason } from '#lib/assistant/api.ts';
	import { listFirstQuestions } from '#lib/dataquery/api.ts';
	import type { FirstQuestion } from '#lib/dataquery/types.ts';
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import AssistantUnavailable from './AssistantUnavailable.svelte';

	// Home's front door to Marmot: a question typed here, or a suggestion picked, opens the panel with a new conversation, so the answer stays beside whatever the person opens next. The suggestions follow what is in this person's Marmot: a pipeline that failed, questions about their own tables, then the usual ones.
	interface Props {
		/** While the catalog is still being set up, the usual ones are about getting started. */
		gettingStarted?: boolean;
		/** Whether a source is connected already. */
		connected?: boolean;
		/** Whether the person may query and there is something in the catalog. */
		ownQuestions?: boolean;
		/** The last run of a pipeline that failed this week. */
		failedRun?: { id: string; pipeline: string };
		/** Whether the page is still finding out the above. */
		settling?: boolean;
	}
	let {
		gettingStarted = false,
		connected = false,
		ownQuestions = false,
		failedRun,
		settling = false
	}: Props = $props();

	const SHOWN = 3;
	const PATIENCE_MS = 2000;
	const PAGE_PATIENCE_MS = 8000;

	let value = $state('');

	// Empty until the page knows what to suggest, or has taken too long to. They keep their room till then and stay as they are after, so that none changes under the pointer.
	let suggestions = $state.raw<AskSuggestion[]>([]);
	// A build may offer suggestions of its own, which come before all others. Both are undefined until they have arrived.
	let added = $state.raw<AskSuggestion[]>();
	let own = $state.raw<FirstQuestion[]>();
	const settled = $derived(suggestions.length > 0);
	function settle() {
		if (!settled) suggestions = added?.length ? added : suggest(own ?? []);
	}
	$effect(() => {
		if (!assistant.ready) return;
		let current = true;
		void addedSuggestions({ gettingStarted }).then((found) => {
			if (current) added = found;
		});
		return () => (current = false);
	});
	$effect(() => {
		if (!assistant.ready || !ownQuestions) return;
		let current = true;
		listFirstQuestions()
			.catch(() => [])
			.then((found) => {
				if (current) own = found;
			});
		return () => (current = false);
	});
	$effect(() => {
		if (!settling && added && (added.length > 0 || own || !ownQuestions)) settle();
	});
	$effect(() => {
		if (settling || !assistant.ready) return;
		const timer = setTimeout(settle, PATIENCE_MS);
		return () => clearTimeout(timer);
	});
	$effect(() => {
		if (!assistant.ready) return;
		const timer = setTimeout(settle, PAGE_PATIENCE_MS);
		return () => clearTimeout(timer);
	});

	const suggest = (own: FirstQuestion[]): AskSuggestion[] =>
		[
			...(failedRun
				? [
						{
							text: m.assistant_suggest_failed_pipeline({
								name: failedRun.pipeline.replace(/[\s_-]*pipeline$/i, '') || failedRun.pipeline
							}),
							icon: 'error',
							detail: `Marmot offered this question. It is about the pipeline ${failedRun.pipeline}, whose last run failed. The id of that run is ${failedRun.id}.`
						}
					]
				: []),
			...todaysQuestions(own, gettingStarted, new Date()).map((q) => ({
				text: q.ask,
				provider: pluginLogo(q.plugin_id),
				detail: `Marmot offered this question. It is about the rows of ${q.tables.join(' and ')}, which query_data can read from the source ${q.source}.`
			})),
			...(gettingStarted
				? [
						...(connected ? [] : [{ text: m.assistant_suggest_warehouse(), icon: 'database' }]),
						{ text: m.assistant_suggest_agents(), icon: 'smart-toy' },
						{ text: m.assistant_suggest_capabilities(), icon: 'info' }
					]
				: [
						{ text: m.assistant_suggest_attention(), icon: 'inbox' },
						...(failedRun ? [] : [{ text: m.assistant_suggest_failed_pipelines(), icon: 'error' }]),
						{ text: m.assistant_suggest_find(), icon: 'search' }
					])
		].slice(0, SHOWN);

	onMount(() => {
		// Coming back from connecting a model shows the box without a reload
		if (assistant.availability !== null && !assistant.ready) void assistant.refresh();
		else void assistant.check();
	});

	function ask(text: string, detail?: string) {
		const question = text.trim();
		if (!question || assistant.running || assistant.limitReached) return;
		value = '';
		assistant.reset();
		assistant.ask(question, {
			...pageContext(page.route.id, page.params, page.url, ''),
			...(detail && { detail })
		});
	}
</script>

{#if assistant.ready}
	<div class="ask">
		<mm-composer
			label={m.assistant_home_label()}
			hide-label
			placeholder={m.assistant_home_placeholder()}
			submit-label={m.assistant_ask()}
			rows={2}
			enter-sends
			{value}
			loading={assistant.running}
			disabled={assistant.limitReached}
			onmm-input={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
			onmm-submit={() => ask(value)}
		></mm-composer>
		<div class="chips" role="group" aria-label={m.assistant_suggestions_label()}>
			{#each suggestions as suggestion (suggestion.text)}
				<!-- A suggestion is asked, or does what it does in the console, straight away rather than left in the box -->
				<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- the library's suggestion has no round form -->
				<button
					class="chip"
					type="button"
					disabled={assistant.running || assistant.limitReached}
					onclick={() =>
						suggestion.run ? suggestion.run() : ask(suggestion.text, suggestion.detail)}
				>
					{#if suggestion.provider}
						<mm-provider-logo provider={suggestion.provider} size="16" decorative
						></mm-provider-logo>
					{:else if suggestion.icon}
						<mm-icon name={suggestion.icon}></mm-icon>
					{/if}
					{suggestion.text}
				</button>
			{/each}
		</div>
	</div>
{:else if isNoModelReason(assistant.availability) || assistant.availability === 'no_access'}
	<div class="ask">
		<AssistantUnavailable />
	</div>
{/if}

<style>
	.ask {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-3);
		inline-size: min(47.5rem, 100%);
		container-type: inline-size;
	}
	/* Room for two rows, or three where the box is narrow, so that nothing below moves when the suggestions change */
	.chips {
		display: flex;
		flex-wrap: wrap;
		align-content: flex-start;
		gap: var(--space-2);
		min-block-size: calc(2 * 2rem + var(--space-2));
	}
	.chip {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
		min-block-size: 2rem;
		max-inline-size: 100%;
		overflow-wrap: anywhere;
		padding: var(--space-1) var(--space-3);
		font: var(--text-caption);
		color: var(--mm-text);
		text-align: start;
		background: var(--mm-surface);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-full);
		cursor: pointer;
		transition:
			border-color var(--mm-dur-press) var(--mm-ease),
			background var(--mm-dur-press) var(--mm-ease);
	}
	.chip:hover:not(:disabled) {
		border-color: var(--mm-control-border);
		background: var(--mm-selected);
	}
	.chip:focus-visible {
		outline: var(--mm-focus-ring-width, 2px) solid var(--mm-text);
		outline-offset: var(--mm-focus-ring-offset, 2px);
	}
	.chip:disabled {
		cursor: default;
		opacity: 0.45;
	}
	.chip mm-icon,
	.chip mm-provider-logo {
		flex: none;
		--mm-icon-size: 16px;
		color: var(--mm-text-3);
	}
	@container (max-width: 34rem) {
		.chips {
			min-block-size: calc(3 * 2rem + 2 * var(--space-2));
		}
	}
</style>
