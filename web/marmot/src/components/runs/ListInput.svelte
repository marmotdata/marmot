<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { shownTags } from '#lib/utils/tags.ts';

	interface Props {
		label: string;
		values: string[];
		help?: string;
		placeholder?: string;
		mono?: boolean;
		required?: boolean;
		error?: string;
		fieldPath?: string;
		onchange?: (values: string[]) => void;
	}

	let {
		label,
		values,
		help,
		placeholder,
		mono = false,
		required = false,
		error,
		fieldPath,
		onchange
	}: Props = $props();

	// A short list of free values: type one and press Enter, and each shows as a removable tag below the field
	let draft = $state('');
	// A configuration sent to the API may hold a value twice or an empty one
	const shown = $derived(shownTags(values));

	function add() {
		const value = draft.trim();
		if (!value || values.includes(value)) {
			draft = '';
			return;
		}
		onchange?.([...shown, value]);
		draft = '';
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-2)" data-field-path={fieldPath}>
	<mm-text-field
		{label}
		{help}
		{error}
		{mono}
		required={required && shown.length === 0}
		optional={!required}
		placeholder={placeholder ?? m.pipelines_press_enter_hint()}
		value={draft}
		oninput={(e: Event) => (draft = (e.currentTarget as HTMLInputElement).value)}
		onkeydowncapture={(e: KeyboardEvent) => {
			// Enter adds the value rather than submitting the pipeline form: caught on the way down, before the field's own listener, which skips implicit submission once the key is handled
			if (e.key === 'Enter' && !e.isComposing) {
				e.preventDefault();
				add();
			}
		}}
		onmm-change={add}
	></mm-text-field>
	{#if shown.length > 0}
		<div class="mm-cluster" style="--mm-gap: var(--space-2)">
			{#each shown as value (value)}
				<mm-tag
					removable
					onmm-remove={() => onchange?.(shown.filter((v) => v !== value))}
					class={mono ? 'mm-mono' : undefined}
				>
					{value}
				</mm-tag>
			{/each}
		</div>
	{/if}
</div>
