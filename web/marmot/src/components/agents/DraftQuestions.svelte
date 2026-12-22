<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { AgentDraftQuestion } from '#lib/agents/api.ts';

	// What the draft could not decide without the person, each answered where it is asked: one of the model's answers, or a few words. An answer redrafts the agent straight away.
	let {
		questions,
		drafting,
		onanswer
	}: {
		questions: AgentDraftQuestion[];
		drafting: boolean;
		onanswer: (question: string, answer: string) => void;
	} = $props();

	function answerTyped(question: string, e: CustomEvent<MmValueDetail>) {
		const answer = e.detail.value.trim();
		if (answer) onanswer(question, answer);
	}
</script>

<ul class="questions" role="list">
	{#each questions as q, i (q.question)}
		<li class="question">
			{#if q.options.length}
				<span class="ask" id="draft-question-{i}">{q.question}</span>
				<div class="options" role="group" aria-labelledby="draft-question-{i}">
					{#each q.options as option (option)}
						<mm-button
							size="sm"
							variant="secondary"
							disabled={drafting}
							onclick={() => onanswer(q.question, option)}
						>
							{option}
						</mm-button>
					{/each}
				</div>
			{:else}
				<mm-text-field
					label={q.question}
					placeholder={m.agents_question_placeholder()}
					disabled={drafting}
					style="inline-size: min(32rem, 100%)"
					onmm-change={(e: CustomEvent<MmValueDetail>) => answerTyped(q.question, e)}
				></mm-text-field>
			{/if}
		</li>
	{/each}
</ul>

<style>
	.questions {
		display: grid;
		gap: var(--space-4);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.question {
		display: grid;
		gap: var(--space-2);
	}
	.ask {
		color: var(--mm-text);
		font: var(--text-label);
	}
	.options {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
