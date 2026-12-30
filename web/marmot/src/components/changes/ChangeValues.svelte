<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { exactJson, fieldChanges } from '#lib/changes/view.ts';
	import type { Plan, Result } from '#lib/changes/api.ts';
	import LongText from './LongText.svelte';

	// What changes, a quiet line per field with its value before and after, as the assistant's own change card has it. States that are not made of fields are shown whole, and a plugin that sends a diff has it shown as it is.
	let { plan }: { plan: Pick<Plan, 'before' | 'after' | 'diff'> | Result } = $props();

	let fields = $derived(fieldChanges(plan.before, plan.after));
	let diff = $derived('diff' in plan ? (plan.diff ?? '') : '');
</script>

{#if fields === null}
	<div class="whole">
		{#if plan.before !== undefined && plan.before !== null}
			<mm-text variant="dense" tone="secondary" block>{m.changes_before()}</mm-text>
			<LongText code json text={exactJson(plan.before)} />
		{/if}
		{#if plan.after !== undefined && plan.after !== null}
			<mm-text variant="dense" tone="secondary" block>{m.changes_after()}</mm-text>
			<LongText code json text={exactJson(plan.after)} />
		{/if}
	</div>
{:else if fields.length}
	<ul>
		{#each fields as line (line.field)}
			<li>
				<span class="field"><LongText text={line.field} limit={100} /></span>
				{#if line.before !== undefined}
					<span class="mm-visually-hidden">{m.changes_before()}</span>
					<LongText text={line.before} limit={200} />
				{:else}
					<span>{m.changes_value_none()}</span>
				{/if}
				<span aria-hidden="true">→</span>
				<span class="mm-visually-hidden">{m.changes_after()}</span>
				<b>
					{#if line.after !== undefined}
						<LongText text={line.after} limit={200} />
					{:else}
						{m.changes_value_removed()}
					{/if}
				</b>
			</li>
		{/each}
	</ul>
{/if}
{#if diff}
	<LongText code text={diff} limit={4000} />
{/if}

<style>
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
	b {
		color: var(--mm-text);
		font-weight: 600;
	}
	.field {
		color: var(--mm-text-3);
	}
	.whole {
		display: grid;
		gap: var(--space-2);
		min-inline-size: 0;
	}
</style>
