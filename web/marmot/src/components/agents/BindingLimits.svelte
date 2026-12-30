<script lang="ts">
	import '@marmotdata/elements/number-field.js';
	import '@marmotdata/elements/fieldset.js';
	import type { Snippet } from 'svelte';
	import type { MmCheckedDetail } from '@marmotdata/elements/classes/checkbox.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import ListInput from '#components/runs/ListInput.svelte';
	import type { DraftBinding, DraftErrors } from '#lib/agents/draft.ts';
	import type { ActionParam, ActionSpec } from '#lib/agents/api.ts';

	// What one bound tool may use, folded away: the values each parameter is held to (a channel, a repository, a namespace), never wider than the manifest allows.
	let {
		binding = $bindable(),
		spec,
		index,
		errors,
		summary = m.agents_bind_narrow_summary(),
		bare = false,
		children
	}: {
		binding: DraftBinding;
		spec: ActionSpec;
		/** The binding's place in the agent's list, which its errors are keyed by. */
		index: number;
		errors: DraftErrors;
		/** The disclosure's label. */
		summary?: string;
		/** Only the fields, for a caller that folds several tools' limits into one place. */
		bare?: boolean;
		/** Other limits on the same tool, shown first. */
		children?: Snippet;
	} = $props();

	// Lists of free strings have no single value to hold them to, so they cannot be limited
	let params = $derived((spec.params ?? []).filter((p) => p.type !== 'string_list'));

	function narrowing(param: ActionParam) {
		binding.params[param.name] ??= { values: [], min: '', max: '' };
		return binding.params[param.name];
	}

	function toggleValue(param: ActionParam, value: string, on: boolean) {
		const n = narrowing(param);
		n.values = on
			? [...n.values.filter((v) => v !== value), value]
			: n.values.filter((v) => v !== value);
	}
</script>

{#snippet fields()}
	{#each params as param (param.name)}
		{@const n = binding.params[param.name]}
		{#if param.type === 'enum' || param.type === 'enum_list'}
			<mm-fieldset label={param.name} description={param.description ?? ''}>
				<div class="values">
					{#each param.enum ?? [] as value (value)}
						<mm-checkbox
							label={value}
							checked={n?.values.includes(value) ?? false}
							onmm-change={(e: CustomEvent<MmCheckedDetail>) =>
								toggleValue(param, value, e.detail.checked)}
						></mm-checkbox>
					{/each}
				</div>
			</mm-fieldset>
		{:else if param.type === 'int'}
			<div class="range">
				<mm-number-field
					label={m.agents_bind_min_label({ name: param.name })}
					min={param.min}
					max={param.max}
					placeholder={String(param.min ?? '')}
					value={n?.min ?? ''}
					error={errors[`actions.${index}.${param.name}`] ?? ''}
					onmm-input={(e: CustomEvent<MmValueDetail>) => (narrowing(param).min = e.detail.value)}
				></mm-number-field>
				<mm-number-field
					label={m.agents_bind_max_label({ name: param.name })}
					min={param.min}
					max={param.max}
					placeholder={String(param.max ?? '')}
					value={n?.max ?? ''}
					onmm-input={(e: CustomEvent<MmValueDetail>) => (narrowing(param).max = e.detail.value)}
				></mm-number-field>
			</div>
		{:else if param.type === 'bool'}
			<mm-select
				label={param.name}
				help={param.description ?? ''}
				value={n?.values[0] ?? ''}
				style="inline-size: 15rem"
				onmm-change={(e: CustomEvent<MmValueDetail>) =>
					(narrowing(param).values = e.detail.value ? [e.detail.value] : [])}
			>
				<mm-option value="" label={m.agents_bind_bool_any()}></mm-option>
				<mm-option value="true" label={m.agents_bind_bool_true()}></mm-option>
				<mm-option value="false" label={m.agents_bind_bool_false()}></mm-option>
			</mm-select>
		{:else}
			<ListInput
				label={param.name}
				help={param.description || m.agents_bind_values_help()}
				mono
				values={n?.values ?? []}
				onchange={(values) => (narrowing(param).values = values)}
			/>
		{/if}
	{/each}
{/snippet}

{#if bare}
	{@render fields()}
{:else if params.length || children}
	<mm-disclosure {summary}>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{@render children?.()}
			{#if params.length}
				<mm-text variant="caption" tone="secondary" block>
					{m.agents_bind_narrow_help()}
				</mm-text>
				{@render fields()}
			{/if}
		</div>
	</mm-disclosure>
{/if}

<style>
	.values {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(11rem, 1fr));
		gap: var(--space-2) var(--space-4);
	}
	.range {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-3);
	}
</style>
