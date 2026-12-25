<script lang="ts">
	import '@marmotdata/elements/fieldset.js';
	import '@marmotdata/elements/cron-field.js';
	import '@marmotdata/elements/key-value-editor.js';
	import type { KeyValuePair } from '@marmotdata/elements/classes/key-value-editor.js';
	import { m } from '#lib/paraglide/messages.js';
	import ListInput from './ListInput.svelte';

	interface BaseConfig {
		tags?: string[];
		external_links?: { name: string; url: string }[];
		filter?: { include?: string[]; exclude?: string[] };
		[key: string]: unknown;
	}

	interface Props {
		cronExpression: string;
		scheduled: boolean;
		config: BaseConfig;
		// Editing a pipeline can pause its schedule without losing it
		disableSchedule?: boolean;
		showPause?: boolean;
		cronError?: string;
		// While the pipeline is saved, as a change made then would be lost
		locked?: boolean;
	}

	let {
		cronExpression = $bindable(),
		scheduled = $bindable(),
		config = $bindable(),
		disableSchedule = $bindable(false),
		showPause = false,
		cronError,
		locked = false
	}: Props = $props();

	// A schedule adds work, so it starts off and its fields appear only once it is switched on
	const DEFAULT_CRON = '0 2 * * *';

	// Example filter patterns are regexes, so they are technical tokens rather than copy
	const includeExample = '^public_.*';
	const excludeExample = '^_tmp_.*';

	// The editor draws its rows anew for a list it did not give itself, which takes the cursor out of the field someone types in
	let typedLinks: KeyValuePair[] = [];
	let links = $derived.by<KeyValuePair[]>(() => {
		const given = (config.external_links ?? []).map((l) => ({ key: l.name, value: l.url }));
		return JSON.stringify(given) === JSON.stringify(typedLinks) ? typedLinks : given;
	});

	function setLinks(typed: KeyValuePair[]) {
		typedLinks = typed;
		config.external_links = typed.map((p) => ({ name: p.key, url: p.value }));
	}

	function setFilter(key: 'include' | 'exclude', values: string[]) {
		config.filter = { ...config.filter, [key]: values };
	}
</script>

<!-- A fieldset greys its fields out. The links have no such state, so they take the same colours here, and inert reaches them and the tags -->
<div class="mm-stack" style="--mm-gap: var(--space-6)" inert={locked}>
	<mm-fieldset disabled={locked}>
		<mm-heading slot="label" level={3} variant="heading-sm">
			{m.pipelines_schedule_label()}
		</mm-heading>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			<mm-switch
				label={m.pipelines_schedule_switch_label()}
				description={m.pipelines_schedule_switch_hint()}
				checked={scheduled}
				onmm-change={(e: CustomEvent<{ checked: boolean }>) => {
					scheduled = e.detail.checked;
					if (scheduled && !cronExpression.trim()) cronExpression = DEFAULT_CRON;
				}}
			></mm-switch>
			{#if scheduled}
				<mm-cron-field
					label={m.pipelines_cron_runs_label()}
					name="cron"
					value={cronExpression}
					error={cronError}
					onmm-input={(e: CustomEvent<{ value: string }>) => (cronExpression = e.detail.value)}
					onmm-change={(e: CustomEvent<{ value: string }>) => (cronExpression = e.detail.value)}
				></mm-cron-field>
				{#if showPause}
					<mm-switch
						label={m.pipelines_disable_schedule_label()}
						description={m.pipelines_disable_schedule_hint()}
						checked={disableSchedule}
						onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
							(disableSchedule = e.detail.checked)}
					></mm-switch>
				{/if}
			{/if}
		</div>
	</mm-fieldset>

	<mm-fieldset disabled={locked}>
		<mm-heading slot="label" level={3} variant="heading-sm">
			{m.pipelines_filters_label()}
		</mm-heading>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			<ListInput
				label={m.pipelines_filter_include_label()}
				help={m.pipelines_filter_include_hint()}
				placeholder={includeExample}
				mono
				values={config.filter?.include ?? []}
				onchange={(values) => setFilter('include', values)}
			/>
			<ListInput
				label={m.pipelines_filter_exclude_label()}
				help={m.pipelines_filter_exclude_hint()}
				placeholder={excludeExample}
				mono
				values={config.filter?.exclude ?? []}
				onchange={(values) => setFilter('exclude', values)}
			/>
			<ListInput
				label={m.common_tags()}
				help={m.pipelines_tags_hint()}
				placeholder={m.pipelines_tags_typeahead_placeholder()}
				values={config.tags ?? []}
				onchange={(values) => (config.tags = values)}
			/>
			<div class="mm-stack" style="--mm-gap: var(--space-2)">
				<mm-text variant="label" tone="secondary">{m.pipelines_external_links_label()}</mm-text>
				<mm-text variant="caption" tone="secondary">{m.pipelines_external_links_hint()}</mm-text>
				<mm-key-value-editor
					class:locked
					label={m.pipelines_external_links_label()}
					key-label={m.common_name()}
					value-label={m.pipelines_url_label()}
					key-placeholder={m.pipelines_link_name_placeholder()}
					value-placeholder="https://"
					add-label={m.pipelines_add_external_link()}
					value={links}
					onmm-change={(e: CustomEvent<{ value: KeyValuePair[] }>) => setLinks(e.detail.value)}
				></mm-key-value-editor>
			</div>
		</div>
	</mm-fieldset>
</div>

<style>
	.locked {
		--mm-surface: var(--mm-sunken);
		--mm-text: var(--mm-text-3);
	}
</style>
