<script lang="ts">
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/icons/define.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { pageContext } from '#lib/assistant/pageContext.ts';
	import { addedSuggestions, type AskSuggestion } from '#lib/assistant/registry.ts';
	import { isNoModelReason } from '#lib/assistant/api.ts';
	import AssistantUnavailable from './AssistantUnavailable.svelte';

	// Home's front door to Marmot: a question typed here, or a suggestion picked, opens the panel with a new conversation, so the answer stays beside whatever the person opens next. While the catalog is still being set up there is little to ask about, so the suggestions are about getting started instead.
	let { gettingStarted = false }: { gettingStarted?: boolean } = $props();

	let value = $state('');

	const usual = $derived<AskSuggestion[]>(
		gettingStarted
			? [
					{ text: m.assistant_suggest_warehouse(), icon: 'database' },
					{ text: m.assistant_suggest_agents(), icon: 'smart-toy' },
					{ text: m.assistant_suggest_capabilities(), icon: 'info' }
				]
			: [
					{ text: m.assistant_suggest_attention(), icon: 'inbox' },
					{ text: m.assistant_suggest_failed_pipelines(), icon: 'error' },
					{ text: m.assistant_suggest_find(), icon: 'search' }
				]
	);

	// A build may offer suggestions of its own, asked for once Marmot can answer them. Until they come, or when there are none, the usual ones stand.
	let added = $state<AskSuggestion[]>([]);
	const suggestions = $derived(added.length > 0 ? added : usual);
	$effect(() => {
		if (!assistant.ready) return;
		let current = true;
		addedSuggestions({ gettingStarted }).then((found) => {
			if (current) added = found;
		});
		return () => (current = false);
	});

	onMount(() => {
		// Coming back from connecting a model shows the box without a reload
		if (assistant.availability !== null && !assistant.ready) void assistant.refresh();
		else void assistant.check();
	});

	function ask(text: string) {
		const question = text.trim();
		if (!question || assistant.running || assistant.limitReached) return;
		value = '';
		assistant.reset();
		assistant.ask(question, pageContext(page.route.id, page.params, page.url, ''));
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
					onclick={() => (suggestion.run ? suggestion.run() : ask(suggestion.text))}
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
