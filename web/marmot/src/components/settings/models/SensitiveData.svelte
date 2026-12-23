<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		setSensitiveData,
		type ModelConnection,
		type SensitiveData,
		type SensitiveDataState
	} from '#lib/models/api.ts';
	import { changedRule, permits } from '#lib/models/sensitive.ts';

	// Where sensitive data may go, saved as it is chosen. Someone who may not change it sees the same with the controls off.

	let {
		rule = $bindable(),
		models,
		canManage
	}: { rule: SensitiveDataState; models: ModelConnection[]; canManage: boolean } = $props();

	const allowedLabel: Record<SensitiveData['allowed'], () => string> = {
		local_private: m.models_sensitive_allowed_local_private,
		local: m.models_sensitive_allowed_local,
		any: m.models_sensitive_allowed_any
	};

	let receivers = $derived(models.filter((c) => permits(rule.allowed, c.location)));
	// One that cannot be used any more stays listed, so what was chosen can be seen and changed
	let stale = $derived(
		rule.continue_on && !receivers.some((c) => c.id === rule.continue_on)
			? (models.find((c) => c.id === rule.continue_on)?.name ??
					m.models_sensitive_continue_removed_option())
			: ''
	);

	const fixedHelp = (fixed: boolean | undefined, part: string, help = '') =>
		fixed ? m.models_default_from_config({ setting: `models.sensitive_data.${part}` }) : help;

	let section = $state<HTMLElement>();

	export const reveal = () => section?.scrollIntoView({ block: 'start', behavior: 'smooth' });

	export async function save(change: Partial<SensitiveData>) {
		const previous = rule;
		const next = changedRule(rule, change, models);
		const dropped =
			!change.continue_on && !next.continue_on
				? models.find((c) => c.id === previous.continue_on && change.allowed)?.name
				: '';
		rule = { ...rule, ...next };
		try {
			rule = await setSensitiveData(next, m.models_sensitive_error());
			if (dropped) toasts.warning(m.models_sensitive_cleared({ name: dropped }));
			else toasts.success(m.models_sensitive_saved());
		} catch (err) {
			rule = previous;
			toasts.error(err instanceof Error ? err.message : m.models_sensitive_error());
		}
	}
</script>

<mm-section
	bind:this={section}
	heading={m.models_sensitive_heading()}
	description={m.models_sensitive_intro()}
>
	<div class="mm-stack" style="--mm-gap: var(--space-5); max-inline-size: 48rem">
		{#if models.length && !receivers.length}
			<mm-callout tone="warning" compact>{m.models_sensitive_no_model()}</mm-callout>
		{/if}
		<mm-select
			label={m.models_sensitive_allowed_label()}
			help={fixedHelp(rule.allowed_from_config, 'allowed')}
			value={rule.allowed}
			disabled={!canManage || !!rule.allowed_from_config}
			style="inline-size: min(28rem, 100%)"
			onmm-change={(e: CustomEvent<{ value: string }>) =>
				save({ allowed: e.detail.value as SensitiveData['allowed'] })}
		>
			{#each Object.entries(allowedLabel) as [value, label] (value)}
				<mm-option {value} label={label()}></mm-option>
			{/each}
		</mm-select>
		{#if rule.allowed !== 'any'}
			<mm-switch
				label={m.models_sensitive_untraced_label()}
				description={fixedHelp(
					rule.untraced_from_config,
					'untraced',
					m.models_sensitive_untraced_help()
				)}
				checked={rule.untraced === 'sensitive'}
				disabled={!canManage || !!rule.untraced_from_config}
				onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
					save({ untraced: e.detail.checked ? 'sensitive' : 'allowed' })}
			></mm-switch>
			<mm-select
				label={m.models_sensitive_continue_label()}
				help={fixedHelp(
					rule.continue_on_from_config,
					'continue_on',
					m.models_sensitive_continue_help()
				)}
				error={rule.continue_on_removed
					? m.models_sensitive_continue_removed()
					: rule.continue_on_not_allowed
						? m.models_sensitive_continue_not_allowed()
						: ''}
				value={rule.continue_on}
				disabled={!canManage || !!rule.continue_on_from_config}
				style="inline-size: min(28rem, 100%)"
				onmm-change={(e: CustomEvent<{ value: string }>) => save({ continue_on: e.detail.value })}
			>
				<mm-option value="" label={m.models_sensitive_continue_stop()}></mm-option>
				{#if stale}
					<mm-option value={rule.continue_on} label={stale} disabled></mm-option>
				{/if}
				{#each receivers as c (c.id)}
					<mm-option value={c.id} label={m.models_sensitive_continue_on({ name: c.name })}
					></mm-option>
				{/each}
			</mm-select>
		{/if}
	</div>
</mm-section>
