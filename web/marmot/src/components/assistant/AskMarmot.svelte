<script lang="ts">
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/elements/suggestion.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { pageContext } from '#lib/assistant/pageContext.ts';
	import { addedSuggestions, pickSuggestion, type AskSuggestion } from '#lib/assistant/registry.ts';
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

	// A suggestion is asked, or does what it does in the console, straight away rather than left in the box
	function onSuggest(e: CustomEvent<MmValueDetail>) {
		e.preventDefault();
		pickSuggestion(suggestions, e.detail.value, ask);
	}
</script>

{#if assistant.ready}
	<div class="ask">
		<mm-composer
			label={m.assistant_home_label()}
			hide-label
			placeholder={m.assistant_home_placeholder()}
			submit-label={m.assistant_ask()}
			suggestions-label={m.assistant_suggestions_label()}
			rows={2}
			enter-sends
			{value}
			loading={assistant.running}
			disabled={assistant.limitReached}
			onmm-input={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
			onmm-submit={() => ask(value)}
			onmm-suggest={onSuggest}
		>
			{#each suggestions as suggestion (suggestion.text)}
				<mm-suggestion
					slot="suggestions"
					variant="row"
					icon={suggestion.icon}
					provider={suggestion.provider}
				>
					{suggestion.text}
				</mm-suggestion>
			{/each}
		</mm-composer>
	</div>
{:else if isNoModelReason(assistant.availability) || assistant.availability === 'no_access'}
	<div class="ask">
		<AssistantUnavailable />
	</div>
{/if}

<style>
	.ask {
		inline-size: min(47.5rem, 100%);
	}
</style>
