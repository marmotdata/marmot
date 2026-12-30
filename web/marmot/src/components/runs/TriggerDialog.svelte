<script lang="ts">
	import '@marmotdata/elements/number-field.js';
	import { untrack } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import type { PipelineTrigger, TriggerSettings } from '#lib/changes/api.ts';
	import { cooldownMinutes, draftOf, missing, paramsOf } from '#lib/changes/pipelineTools.ts';
	import { visible } from '#lib/changes/view.ts';

	// What an event has to be told before it can be switched on, and how often one that repeats is passed on
	let {
		trigger,
		turningOn,
		busy,
		error,
		onsave,
		onclose
	}: {
		trigger: PipelineTrigger;
		turningOn: boolean;
		busy: boolean;
		error: string;
		onsave: (settings: TriggerSettings) => void;
		onclose: () => void;
	} = $props();

	const DEFAULT_MINUTES = 30;

	let draft = $state(untrack(() => draftOf(trigger.params, trigger.settings?.params)));
	let minutes = $state(
		untrack(() => String(cooldownMinutes(trigger.settings?.cooldown) ?? DEFAULT_MINUTES))
	);
	let wrong = $state<Record<string, string>>({});

	const label = (name: string) => {
		const words = name.replaceAll('_', ' ');
		return words.charAt(0).toUpperCase() + words.slice(1);
	};
	const lines = (name: string) =>
		String(draft[name] ?? '')
			.split('\n')
			.filter(Boolean);

	function pick(name: string, value: string, on: boolean) {
		draft[name] = (on ? [...lines(name), value] : lines(name).filter((v) => v !== value)).join(
			'\n'
		);
	}

	function save() {
		wrong = {};
		const p = missing(trigger.params, draft);
		if (p) {
			wrong = { [p.name]: p.type === 'int' ? m.changes_field_number() : m.changes_field_needed() };
			return;
		}
		const every = Number(minutes);
		if (!Number.isInteger(every) || every < 1 || every > 1440) {
			wrong = { cooldown: m.changes_cooldown_wrong() };
			return;
		}
		onsave({ params: paramsOf(trigger.params, draft), cooldown: `${every}m` });
	}
</script>

<mm-dialog
	open
	heading={visible(trigger.title || trigger.name)}
	description={visible(trigger.description)}
	onmm-close={onclose}
>
	<div class="mm-stack" style="--mm-gap: var(--space-4)">
		{#if error}<mm-callout tone="danger" urgent>{visible(error)}</mm-callout>{/if}
		{#each trigger.params as p (p.name)}
			{#if p.type === 'bool'}
				<mm-checkbox
					label={label(p.name)}
					help={visible(p.description)}
					checked={draft[p.name] === true}
					onmm-change={(e: CustomEvent<{ checked: boolean }>) => (draft[p.name] = e.detail.checked)}
				></mm-checkbox>
			{:else if p.type === 'enum'}
				<mm-select
					label={label(p.name)}
					help={visible(p.description)}
					required={p.required}
					value={String(draft[p.name] ?? '')}
					error={wrong[p.name] ?? ''}
					onmm-change={(e: CustomEvent<{ value: string }>) => (draft[p.name] = e.detail.value)}
				>
					{#each p.enum ?? [] as value (value)}<mm-option {value}>
							{visible(value)}
						</mm-option>{/each}
				</mm-select>
			{:else if p.type === 'enum_list'}
				<fieldset>
					<legend>{label(p.name)}</legend>
					<mm-text variant="dense" tone="secondary" block>{visible(p.description)}</mm-text>
					{#each p.enum ?? [] as value (value)}
						<mm-checkbox
							label={visible(value)}
							checked={lines(p.name).includes(value)}
							onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
								pick(p.name, value, e.detail.checked)}
						></mm-checkbox>
					{/each}
					{#if wrong[p.name]}
						<mm-text variant="dense" tone="danger" role="alert">{wrong[p.name]}</mm-text>
					{/if}
				</fieldset>
			{:else if p.type === 'string_list'}
				<mm-textarea
					label={label(p.name)}
					help={m.changes_field_lines({ description: visible(p.description) })}
					required={p.required}
					rows={3}
					value={String(draft[p.name] ?? '')}
					error={wrong[p.name] ?? ''}
					onmm-input={(e: CustomEvent<{ value: string }>) => (draft[p.name] = e.detail.value)}
				></mm-textarea>
			{:else if p.type === 'int'}
				<mm-number-field
					label={label(p.name)}
					help={visible(p.description)}
					required={p.required}
					min={p.min ?? 0}
					max={p.max}
					value={String(draft[p.name] ?? '')}
					error={wrong[p.name] ?? ''}
					onmm-input={(e: CustomEvent<{ value: string }>) => (draft[p.name] = e.detail.value)}
				></mm-number-field>
			{:else}
				<mm-text-field
					label={label(p.name)}
					help={visible(p.description)}
					required={p.required}
					maxlength={p.max_length}
					value={String(draft[p.name] ?? '')}
					error={wrong[p.name] ?? ''}
					onmm-input={(e: CustomEvent<{ value: string }>) => (draft[p.name] = e.detail.value)}
				></mm-text-field>
			{/if}
		{/each}
		<mm-number-field
			label={m.changes_cooldown()}
			help={m.changes_cooldown_help()}
			unit={m.changes_cooldown_unit()}
			min={1}
			max={1440}
			value={minutes}
			error={wrong.cooldown ?? ''}
			onmm-input={(e: CustomEvent<{ value: string }>) => (minutes = e.detail.value)}
		></mm-number-field>
	</div>
	<mm-button slot="footer" variant="secondary" onclick={onclose}>{m.common_cancel()}</mm-button>
	<mm-button slot="footer" variant="primary" loading={busy} onclick={save}>
		{turningOn ? m.changes_event_switch_on() : m.changes_event_save()}
	</mm-button>
</mm-dialog>

<style>
	fieldset {
		display: grid;
		gap: var(--space-2);
		margin: 0;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		font: var(--text-label);
	}
</style>
