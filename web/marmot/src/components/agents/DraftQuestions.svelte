<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { AgentDraftQuestion } from '#lib/agents/api.ts';

	// What the draft could not decide without the person, asked straight under its instructions since an answer changes the rest: one of the model's answers, or a few words. An answer redrafts the agent straight away.
	let {
		questions,
		drafting,
		onanswer
	}: {
		questions: AgentDraftQuestion[];
		drafting: boolean;
		onanswer: (question: string, answer: string) => void;
	} = $props();

	function answerTyped(question: string, value: string) {
		const answer = value.trim();
		if (answer && !drafting) onanswer(question, answer);
	}

	/** Enter in a field sends the form around it, which here would save the agent without the answer. */
	function onEnter(question: string, e: KeyboardEvent) {
		if (e.key !== 'Enter' || e.isComposing) return;
		e.preventDefault();
		answerTyped(question, (e.currentTarget as HTMLElement & { value: string }).value);
	}
</script>

{#if questions.length}
	<section class="part" aria-labelledby="part-questions" aria-busy={drafting}>
		<h3 id="part-questions" class="part-heading">{m.agents_part_questions()}</h3>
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
							onkeydowncapture={(e: KeyboardEvent) => onEnter(q.question, e)}
							onmm-change={(e: CustomEvent<MmValueDetail>) =>
								answerTyped(q.question, e.detail.value)}
						></mm-text-field>
					{/if}
				</li>
			{/each}
		</ul>
	</section>
{/if}

<style>
	.part {
		display: grid;
		gap: var(--space-3);
	}
	.part-heading {
		margin: 0;
		color: var(--mm-text);
		font: var(--text-heading-sm);
	}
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
