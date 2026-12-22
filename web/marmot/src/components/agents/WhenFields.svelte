<script lang="ts">
	import '@marmotdata/elements/cron-field.js';
	import '@marmotdata/elements/date-field.js';
	import '@marmotdata/elements/multiselect.js';
	import '@marmotdata/elements/number-field.js';
	import '@marmotdata/elements/radio-group.js';
	import { hasProviderMark } from '@marmotdata/icons';
	import type { MmCheckedDetail } from '@marmotdata/elements/classes/checkbox.js';
	import { nextRuns } from '@marmotdata/elements/classes/cron-field.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { getLocale } from '#lib/paraglide/runtime.js';
	import ListInput from '#components/runs/ListInput.svelte';
	import {
		COOLDOWN_CHOICES,
		FLOOD_THRESHOLD,
		QUEUE_MAX,
		chooseSource,
		cronFor,
		everyFromCron,
		setScheduleKind,
		setWhen,
		type DraftErrors,
		type Every,
		type ScheduleKind,
		type AgentDraft,
		type WhenMode
	} from '#lib/agents/draft.ts';
	import {
		anyInstanceLabel,
		eventChoices,
		instancesLabel,
		isGenericWebhook,
		sameProblemWords,
		sampleEvent,
		sourceIcon,
		sourceName,
		targetKinds
	} from '#lib/agents/events.ts';
	import { formatUtcDay } from '#lib/agents/format.ts';
	import { durationWords, whenRows } from '#lib/agents/summary.ts';
	import type { AlertLabelMatcher, Concurrency, EventSource, Repeat } from '#lib/agents/api.ts';
	import AlertSetup from './AlertSetup.svelte';

	// When an agent runs, as three tiles: only when someone runs it, on a schedule, or when something happens. A schedule is said in words, with cron behind More options. Something happening is chosen one level at a time: where from, what happens, only when, then two plain questions about repeats and runs already going, with what they decide said back at the foot. Identifiers are shown small beside the words for those who know them, never instead of them.
	let {
		draft = $bindable(),
		sources,
		canSetUpAlerts,
		errors,
		onsourceschange
	}: {
		draft: AgentDraft;
		/** Where events can come from; null while loading. */
		sources: EventSource[] | null;
		/** The viewer may set up alert sources, so a system without one is set up where it is chosen. */
		canSetUpAlerts: boolean;
		errors: DraftErrors;
		/** Something was set up or connected: read the sources again. */
		onsourceschange?: () => void | Promise<void>;
	} = $props();

	const EVERY: Every[] = ['hour', 'day', 'weekday', 'week', 'month'];
	const WEEK_DAYS = ['1', '2', '3', '4', '5', '6', '0'];
	const MONTH_DAYS = Array.from({ length: 28 }, (_, i) => String(i + 1));
	const MINUTES = Array.from({ length: 12 }, (_, i) => String(i * 5).padStart(2, '0'));
	const OPS: AlertLabelMatcher['op'][] = ['=', '!=', '=~', '!~'];

	let tiles = $derived<{ value: WhenMode; title: string; hint: string }[]>([
		{
			value: 'manual',
			title: m.agents_when_manual(),
			hint: m.agents_when_manual_hint()
		},
		{
			value: 'schedule',
			title: m.agents_when_schedule(),
			hint: m.agents_when_schedule_hint()
		},
		{
			value: 'event',
			title: m.agents_when_event(),
			hint: m.agents_when_event_hint()
		}
	]);

	// Choosing again from the list, after a source has been chosen
	let changing = $state(false);
	// The one "Only when" chip whose editor is open
	let openChip = $state('');

	let source = $derived(
		sources?.find(
			(s) =>
				s.kind === draft.on.kind &&
				(s.kind === 'catalogue' || s.kind === 'pipelines' || s.plugin === draft.on.plugin)
		)
	);
	let marmot = $derived(
		(sources ?? []).filter((s) => s.kind === 'catalogue' || s.kind === 'pipelines')
	);
	let infrastructure = $derived((sources ?? []).filter((s) => s.kind === 'plugin'));
	let alerting = $derived((sources ?? []).filter((s) => s.kind === 'alert'));
	let choices = $derived(eventChoices(source));
	// An alerting system chosen before anything sends its alerts is set up in place, before anything else about it
	let settingUp = $derived(!!source && source.kind === 'alert' && !source.ready);
	// Events the agent already lists stay offered when the runner stops reporting them, so they can be seen and removed
	let offered = $derived([
		...choices.filter((c) => c.allowed),
		...draft.on.events
			.filter((e) => !choices.some((c) => c.name === e && c.allowed))
			.map((e) => ({
				name: e,
				sentence: choices.find((c) => c.name === e)?.sentence ?? e,
				hint: '',
				raw: e,
				allowed: false,
				off: false
			}))
	]);
	let refused = $derived(choices.filter((c) => !c.allowed && !draft.on.events.includes(c.name)));
	let instanceNames = $derived([
		...new Set([...(source?.instances ?? []).map((i) => i.name), ...draft.on.sources])
	]);
	let namespaceOptions = $derived([
		...new Set([
			...(source?.instances ?? [])
				.filter((i) => !draft.on.sources.length || draft.on.sources.includes(i.name))
				.flatMap((i) => i.namespaces ?? []),
			...draft.on.namespaces
		])
	]);
	let kindOptions = $derived([
		...new Set([...targetKinds(source, draft.on.events), ...draft.on.kinds])
	]);
	let pipelineOptions = $derived(
		source?.pipelines ? [...new Set([...source.pipelines, ...draft.on.pipelines])] : null
	);
	let cooldownOptions = $derived(
		COOLDOWN_CHOICES.includes(draft.cooldown)
			? COOLDOWN_CHOICES
			: [...COOLDOWN_CHOICES, draft.cooldown]
	);
	// One next run, so there is no doubt about the time zone or the day
	let nextRun = $derived.by(() => {
		if (draft.when !== 'schedule' || draft.scheduleKind !== 'repeat') return '';
		try {
			const [next] = nextRuns(cronFor(draft), new Date(), 1);
			return next ? formatUtcDay(next.toISOString()) : '';
		} catch {
			return '';
		}
	});
	let summary = $derived(whenRows(draft));

	function pickWhen(value: string) {
		setWhen(draft, value as WhenMode);
	}

	function pick(s: EventSource) {
		chooseSource(draft, s.kind, s.plugin ?? '');
		changing = false;
		openChip = '';
	}

	function toggleEvent(name: string, on: boolean) {
		draft.on.events = on
			? [...draft.on.events.filter((e) => e !== name), name]
			: draft.on.events.filter((e) => e !== name);
	}

	function everyLabel(every: Every): string {
		switch (every) {
			case 'hour':
				return m.agents_every_hour();
			case 'day':
				return m.agents_every_day();
			case 'weekday':
				return m.agents_every_weekday();
			case 'week':
				return m.agents_every_week();
			case 'month':
				return m.agents_every_month();
			default:
				return m.agents_every_custom();
		}
	}

	// The locale's own day name: 29 November 2026 is a Sunday, day 0
	function dayName(day: string): string {
		return new Date(Date.UTC(2026, 10, 29 + Number(day))).toLocaleDateString(getLocale(), {
			weekday: 'long',
			timeZone: 'UTC'
		});
	}

	function detail(s: EventSource): string {
		if (s.kind === 'pipelines' && s.pipelines) return '';
		if (s.kind === 'alert' && s.instances.length === 1)
			return m.agents_alert_from({ name: s.instances[0].name });
		if (s.kind === 'plugin' || s.kind === 'alert') {
			if (!s.instances.length) return '';
			if (s.kind === 'plugin' && !s.instances.some((i) => i.connected))
				return m.agents_source_offline();
			return instancesLabel(s.kind, s.plugin ?? '', s.instances.length);
		}
		return '';
	}

	function chipLabel(chip: string): string {
		const on = draft.on;
		const list = (values: string[], any: string) => (values.length ? values.join(', ') : any);
		switch (chip) {
			case 'sources':
				return list(on.sources, anyInstanceLabel(on.kind, on.plugin));
			case 'namespaces':
				return on.namespaces.length
					? m.agents_only_in({ values: on.namespaces.join(', ') })
					: m.agents_only_any_namespace();
			case 'kinds':
				return list(on.kinds, m.agents_only_any_kind());
			case 'name':
				return on.namePrefix.trim()
					? m.agents_only_named({ prefix: on.namePrefix.trim() })
					: m.agents_only_any_name();
			case 'severities':
				return list(on.severities, m.agents_only_any_severity());
			case 'labels':
				return on.matchers.length
					? on.matchers.map((x) => `${x.name}${x.op}${x.value}`).join(', ')
					: m.agents_only_any_labels();
			case 'asset_types':
				return list(on.assetTypes, m.agents_only_any_asset_type());
			case 'providers':
				return list(on.providers, m.agents_only_any_provider());
			case 'pipelines':
				return list(on.pipelines, m.agents_only_any_pipeline());
			default:
				return chip;
		}
	}

	let chips = $derived.by(() => {
		switch (draft.on.kind) {
			case 'plugin':
				return ['sources', 'namespaces', 'kinds', 'name'];
			case 'alert':
				return isGenericWebhook(draft.on) ? ['sources'] : ['sources', 'severities', 'labels'];
			case 'catalogue':
				return ['asset_types', 'providers'];
			case 'pipelines':
				return ['pipelines'];
			default:
				return [];
		}
	});

	function toggleChip(chip: string) {
		openChip = openChip === chip ? '' : chip;
	}

	function opLabel(op: AlertLabelMatcher['op']): string {
		switch (op) {
			case '=':
				return m.agents_matcher_op_equals();
			case '!=':
				return m.agents_matcher_op_not_equals();
			case '=~':
				return m.agents_matcher_op_matches();
			default:
				return m.agents_matcher_op_not_matches();
		}
	}

	function useSimpleChoices() {
		const read = everyFromCron(draft.cron);
		Object.assign(draft, read.every === 'custom' ? { ...read, every: 'week' } : read);
	}
</script>

{#snippet logo(s: EventSource, size: number)}
	{#if s.kind === 'plugin' && s.plugin && hasProviderMark(s.plugin)}
		<mm-provider-logo provider={s.plugin} {size} decorative></mm-provider-logo>
	{:else if s.kind === 'alert' && s.plugin && hasProviderMark(s.plugin)}
		<mm-provider-logo provider={s.plugin} {size} decorative></mm-provider-logo>
	{:else}
		<mm-icon name={sourceIcon(s.kind)} {size} aria-hidden="true"></mm-icon>
	{/if}
{/snippet}

{#snippet sourceRow(s: EventSource)}
	{@const notSetUp = s.kind === 'alert' && !s.ready}
	<mm-list-item
		interactive
		selected={draft.on.kind === s.kind && (draft.on.plugin || '') === (s.plugin ?? '')}
		onmm-activate={() => pick(s)}
	>
		<span slot="start">{@render logo(s, 16)}</span>
		{sourceName(s.kind, s.plugin)}
		{#if notSetUp}
			<span slot="end" class="quiet">
				{canSetUpAlerts || s.connect ? m.agents_source_set_up() : m.agents_source_not_set_up()}
			</span>
		{:else if detail(s)}
			<span slot="end" class="quiet">{detail(s)}</span>
		{/if}
	</mm-list-item>
{/snippet}

{#snippet group(title: string, items: EventSource[], empty: string)}
	<div class="group">
		<span class="mm-label">{title}</span>
		{#if items.length}
			<mm-list dense>
				{#each items as s (s.kind + (s.plugin ?? ''))}
					{@render sourceRow(s)}
				{/each}
			</mm-list>
		{:else}
			<p class="quiet">{empty}</p>
		{/if}
	</div>
{/snippet}

<div class="when">
	<div class="mm-stack" style="--mm-gap: var(--space-2)">
		<mm-radio-group
			variant="tiles"
			label={m.agents_when_label()}
			hide-label
			value={draft.when}
			onmm-change={(e: CustomEvent<MmValueDetail>) => pickWhen(e.detail.value)}
		>
			{#each tiles as tile (tile.value)}
				<mm-radio value={tile.value} description={tile.hint}>{tile.title}</mm-radio>
			{/each}
		</mm-radio-group>
	</div>

	{#if draft.when === 'schedule'}
		<section class="mm-stack" style="--mm-gap: var(--space-4)">
			<mm-segmented-control
				label={m.agents_schedule_kind_label()}
				hide-label
				value={draft.scheduleKind}
				onmm-change={(e: CustomEvent<MmValueDetail>) =>
					setScheduleKind(draft, e.detail.value as ScheduleKind)}
			>
				<mm-segment value="once">{m.agents_schedule_once()}</mm-segment>
				<mm-segment value="repeat">{m.agents_schedule_repeat()}</mm-segment>
			</mm-segmented-control>

			{#if draft.scheduleKind === 'once'}
				<mm-date-time-field
					label={m.agents_run_at_label()}
					zone={m.agents_utc()}
					value={draft.runAt}
					error={errors.runAt ?? ''}
					style="inline-size: 16rem"
					onmm-input={(e: CustomEvent<MmValueDetail>) => (draft.runAt = e.detail.value)}
				></mm-date-time-field>
				{#if !errors.runAt && !draft.runAt}
					<p class="quiet">{m.agents_once_ran_on_save()}</p>
				{/if}
			{:else}
				{#if draft.every === 'custom'}
					<p class="quiet">{m.agents_schedule_custom_note()}</p>
				{:else}
					<div class="row">
						<mm-select
							label={m.agents_every_label()}
							value={draft.every}
							style="inline-size: 12rem"
							onmm-change={(e: CustomEvent<MmValueDetail>) =>
								(draft.every = e.detail.value as Every)}
						>
							{#each EVERY as every (every)}
								<mm-option value={every} label={everyLabel(every)}></mm-option>
							{/each}
						</mm-select>
						{#if draft.every === 'week'}
							<mm-select
								label={m.agents_on_day_label()}
								value={draft.weekDay}
								style="inline-size: 11rem"
								onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.weekDay = e.detail.value)}
							>
								{#each WEEK_DAYS as day (day)}
									<mm-option value={day} label={dayName(day)}></mm-option>
								{/each}
							</mm-select>
						{:else if draft.every === 'month'}
							<mm-select
								label={m.agents_on_date_label()}
								value={draft.monthDay}
								style="inline-size: 8rem"
								onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.monthDay = e.detail.value)}
							>
								{#each MONTH_DAYS as day (day)}
									<mm-option value={day} label={day}></mm-option>
								{/each}
							</mm-select>
						{/if}
						{#if draft.every === 'hour'}
							<mm-select
								label={m.agents_minutes_past_label()}
								value={draft.at.slice(3)}
								error={errors.at ?? ''}
								style="inline-size: 9rem"
								onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.at = `00:${e.detail.value}`)}
							>
								{#each MINUTES as minute (minute)}
									<mm-option value={minute} label={minute}></mm-option>
								{/each}
							</mm-select>
						{:else}
							<mm-time-field
								label={m.agents_at_label()}
								zone={m.agents_utc()}
								value={draft.at}
								error={errors.at ?? ''}
								style="inline-size: 10rem"
								onmm-input={(e: CustomEvent<MmValueDetail>) => (draft.at = e.detail.value)}
							></mm-time-field>
						{/if}
					</div>
				{/if}
				{#if !errors.at && nextRun}
					<p class="next">
						<span class="mm-label">{m.agents_next_run_label()}</span>
						<span>{nextRun}</span>
					</p>
				{/if}
				<mm-disclosure summary={m.agents_more_options()} open={draft.every === 'custom'}>
					<div class="mm-stack" style="--mm-gap: var(--space-3)">
						<mm-cron-field
							label={m.agents_cron_label()}
							name="cron"
							hide-presets
							run-count={1}
							value={cronFor(draft)}
							error={errors.cron ?? ''}
							onmm-change={(e: CustomEvent<{ value: string }>) => {
								if (e.detail.value.trim() === cronFor(draft)) return;
								draft.cron = e.detail.value;
								draft.every = 'custom';
							}}
						></mm-cron-field>
						{#if draft.every === 'custom'}
							<div>
								<mm-button size="sm" variant="ghost" onclick={useSimpleChoices}>
									{m.agents_schedule_simple()}
								</mm-button>
							</div>
						{/if}
					</div>
				</mm-disclosure>
			{/if}
		</section>
	{:else if draft.when === 'event'}
		<section class="mm-stack" style="--mm-gap: var(--space-5)" aria-labelledby="on-where">
			<div class="mm-stack" style="--mm-gap: var(--space-2)">
				<h3 id="on-where" class="sub">{m.agents_on_where()}</h3>
				{#if sources === null}
					<mm-skeleton loading count={4}></mm-skeleton>
				{:else if draft.on.kind && !changing}
					<div class="chosen">
						{#if source}{@render logo(source, 20)}{/if}
						<span class="chosen-name">{sourceName(draft.on.kind, draft.on.plugin)}</span>
						{#if source && detail(source)}<span class="quiet">{detail(source)}</span>{/if}
						<mm-button size="sm" variant="ghost" onclick={() => (changing = true)}>
							{m.agents_on_change()}
						</mm-button>
					</div>
					{#if errors['on.plugin'] || errors['on.sources']}
						<span class="mm-help mm-help--error">
							{errors['on.plugin'] || errors['on.sources']}
						</span>
					{/if}
					{#if settingUp && source}
						<AlertSetup {source} canSetUp={canSetUpAlerts} onready={() => onsourceschange?.()} />
					{/if}
				{:else}
					<div class="groups">
						{@render group(m.agents_on_group_marmot(), marmot, '')}
						{@render group(
							m.agents_on_group_infrastructure(),
							infrastructure,
							m.agents_on_no_runners()
						)}
						{@render group(m.agents_on_group_alerts(), alerting, '')}
					</div>
					{#if errors['on.kind']}
						<span class="mm-help mm-help--error">{errors['on.kind']}</span>
					{/if}
				{/if}
			</div>

			{#if draft.on.kind && !changing && !settingUp}
				<fieldset class="part">
					<legend class="sub">{m.agents_on_what()}</legend>
					{#if draft.on.kind === 'catalogue'}
						<p class="quiet">{m.agents_on_catalogue_note()}</p>
					{/if}
					{#if draft.on.kind === 'pipelines'}
						<p class="event-line">{m.agents_ev_ingestion_finished()}</p>
						<mm-segmented-control
							label={m.agents_result_label()}
							value={draft.on.result}
							onmm-change={(e: CustomEvent<MmValueDetail>) =>
								(draft.on.result = e.detail.value as '' | 'succeeded' | 'failed')}
						>
							<mm-segment value="succeeded">{m.agents_result_succeeded()}</mm-segment>
							<mm-segment value="failed">{m.agents_result_failed()}</mm-segment>
							<mm-segment value="">{m.agents_result_any()}</mm-segment>
						</mm-segmented-control>
					{:else}
						<ul class="events">
							{#each offered as choice (choice.name)}
								<li>
									<mm-checkbox
										label={choice.sentence}
										description={choice.hint}
										checked={draft.on.events.includes(choice.name)}
										onmm-change={(e: CustomEvent<MmCheckedDetail>) =>
											toggleEvent(choice.name, e.detail.checked)}
									></mm-checkbox>
									<code class="raw">{choice.raw}</code>
									{#if choice.off}<mm-tag>{m.agents_switched_off()}</mm-tag>{/if}
								</li>
							{/each}
						</ul>
						{#if !offered.length}
							<p class="quiet">{m.agents_on_no_events()}</p>
						{/if}
					{/if}
					{#if errors['on.events']}
						<span class="mm-help mm-help--error">{errors['on.events']}</span>
					{/if}
					{#if refused.length}
						<mm-disclosure
							summary={m.agents_not_allowed({
								count: refused.length,
								formatted: String(refused.length)
							})}
						>
							<div class="mm-stack" style="--mm-gap: var(--space-2)">
								<p class="quiet">{m.agents_not_allowed_note()}</p>
								<ul class="refused">
									{#each refused as choice (choice.name)}
										<li>{choice.sentence} <code class="raw">{choice.raw}</code></li>
									{/each}
								</ul>
							</div>
						</mm-disclosure>
					{/if}
				</fieldset>

				<div class="part">
					<span class="sub" id="on-only">{m.agents_on_only()}</span>
					<div class="chips" role="group" aria-labelledby="on-only">
						{#each chips as chip (chip)}
							<mm-button
								size="sm"
								variant="secondary"
								icon={openChip === chip ? 'expand-less' : 'expand-more'}
								expanded={openChip === chip ? 'true' : 'false'}
								onclick={() => toggleChip(chip)}
							>
								{chipLabel(chip)}
							</mm-button>
						{/each}
					</div>
					{#if openChip}
						<div class="chip-editor">
							{#if openChip === 'sources'}
								<mm-multiselect
									label={draft.on.kind === 'alert'
										? m.agents_only_sources_label()
										: m.agents_only_clusters_label()}
									placeholder={anyInstanceLabel(draft.on.kind, draft.on.plugin)}
									value={draft.on.sources}
									style="inline-size: min(24rem, 100%)"
									onmm-change={(e: CustomEvent<{ value: string[] }>) =>
										(draft.on.sources = e.detail.value)}
								>
									{#each instanceNames as name (name)}
										<mm-option value={name} label={name}></mm-option>
									{/each}
								</mm-multiselect>
							{:else if openChip === 'namespaces'}
								{#if namespaceOptions.length}
									<mm-multiselect
										label={m.agents_only_namespaces_label()}
										placeholder={m.agents_only_any_namespace()}
										value={draft.on.namespaces}
										style="inline-size: min(24rem, 100%)"
										onmm-change={(e: CustomEvent<{ value: string[] }>) =>
											(draft.on.namespaces = e.detail.value)}
									>
										{#each namespaceOptions as ns (ns)}
											<mm-option value={ns} label={ns}></mm-option>
										{/each}
									</mm-multiselect>
								{:else}
									<ListInput
										label={m.agents_only_namespaces_label()}
										mono
										values={draft.on.namespaces}
										onchange={(values) => (draft.on.namespaces = values)}
									/>
								{/if}
							{:else if openChip === 'kinds'}
								<mm-multiselect
									label={m.agents_only_kinds_label()}
									placeholder={m.agents_only_any_kind()}
									value={draft.on.kinds}
									style="inline-size: min(24rem, 100%)"
									onmm-change={(e: CustomEvent<{ value: string[] }>) =>
										(draft.on.kinds = e.detail.value)}
								>
									{#each kindOptions as kind (kind)}
										<mm-option value={kind} label={kind}></mm-option>
									{/each}
								</mm-multiselect>
							{:else if openChip === 'name'}
								<mm-text-field
									label={m.agents_only_name_label()}
									mono
									value={draft.on.namePrefix}
									style="inline-size: min(20rem, 100%)"
									onmm-input={(e: CustomEvent<MmValueDetail>) =>
										(draft.on.namePrefix = e.detail.value)}
								></mm-text-field>
							{:else if openChip === 'severities'}
								<ListInput
									label={m.agents_only_severities_label()}
									help={m.agents_only_severities_help()}
									mono
									values={draft.on.severities}
									onchange={(values) => (draft.on.severities = values)}
								/>
							{:else if openChip === 'labels'}
								<div class="mm-stack" style="--mm-gap: var(--space-2)">
									{#each draft.on.matchers as matcher, index (index)}
										<div class="matcher">
											<mm-text-field
												label={m.agents_matcher_name_label()}
												hide-label
												placeholder={m.agents_matcher_name_placeholder()}
												mono
												value={matcher.name}
												error={errors[`on.matchers.${index}`] ?? ''}
												onmm-input={(e: CustomEvent<MmValueDetail>) =>
													(matcher.name = e.detail.value)}
											></mm-text-field>
											<mm-select
												label={m.agents_matcher_op_label()}
												hide-label
												value={matcher.op}
												onmm-change={(e: CustomEvent<MmValueDetail>) =>
													(matcher.op = e.detail.value as AlertLabelMatcher['op'])}
											>
												{#each OPS as op (op)}
													<mm-option value={op} label={opLabel(op)}></mm-option>
												{/each}
											</mm-select>
											<mm-text-field
												label={m.agents_matcher_value_label()}
												hide-label
												placeholder={m.agents_matcher_value_placeholder()}
												mono
												value={matcher.value}
												onmm-input={(e: CustomEvent<MmValueDetail>) =>
													(matcher.value = e.detail.value)}
											></mm-text-field>
											<mm-button
												variant="ghost"
												icon="close"
												icon-only
												label={m.agents_matcher_remove({ n: index + 1 })}
												onclick={() =>
													(draft.on.matchers = draft.on.matchers.filter((_, i) => i !== index))}
											></mm-button>
										</div>
									{/each}
									<div>
										<mm-button
											size="sm"
											variant="secondary"
											icon="add"
											onclick={() =>
												(draft.on.matchers = [
													...draft.on.matchers,
													{ name: '', op: '=', value: '' }
												])}
										>
											{m.agents_matcher_add()}
										</mm-button>
									</div>
								</div>
							{:else if openChip === 'asset_types'}
								<ListInput
									label={m.agents_only_asset_types_label()}
									mono
									values={draft.on.assetTypes}
									onchange={(values) => (draft.on.assetTypes = values)}
								/>
							{:else if openChip === 'providers'}
								<ListInput
									label={m.agents_only_providers_label()}
									mono
									values={draft.on.providers}
									onchange={(values) => (draft.on.providers = values)}
								/>
							{:else if openChip === 'pipelines'}
								{#if pipelineOptions}
									<mm-multiselect
										label={m.agents_only_pipelines_label()}
										placeholder={m.agents_only_any_pipeline()}
										value={draft.on.pipelines}
										style="inline-size: min(24rem, 100%)"
										onmm-change={(e: CustomEvent<{ value: string[] }>) =>
											(draft.on.pipelines = e.detail.value)}
									>
										{#each pipelineOptions as name (name)}
											<mm-option value={name} label={name}></mm-option>
										{/each}
									</mm-multiselect>
								{:else}
									<ListInput
										label={m.agents_only_pipelines_label()}
										mono
										values={draft.on.pipelines}
										onchange={(values) => (draft.on.pipelines = values)}
									/>
								{/if}
							{/if}
						</div>
					{/if}
				</div>

				<div class="part">
					<mm-radio-group
						label={m.agents_repeat_label()}
						value={draft.repeat}
						onmm-change={(e: CustomEvent<MmValueDetail>) =>
							(draft.repeat = e.detail.value as Repeat)}
					>
						<!-- The duration belongs to "Start again only after", so that option comes last and its choice opens directly under it -->
						<mm-radio value="every_time">{m.agents_repeat_every_time()}</mm-radio>
						<mm-radio value="after_cooldown">{m.agents_repeat_after_label()}</mm-radio>
					</mm-radio-group>
					{#if draft.repeat === 'after_cooldown'}
						<mm-select
							class="indent"
							label={m.agents_cooldown_label()}
							hide-label
							value={draft.cooldown}
							error={errors.cooldown ?? ''}
							style="inline-size: 12rem"
							onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.cooldown = e.detail.value)}
						>
							{#each cooldownOptions as seconds (seconds)}
								<mm-option value={seconds} label={durationWords(Number(seconds))}></mm-option>
							{/each}
						</mm-select>
					{/if}
					<p class="quiet">{sameProblemWords(draft.on.kind, draft.on.plugin)}</p>
				</div>

				<div class="part">
					<mm-radio-group
						label={m.agents_running_label()}
						value={draft.concurrency}
						onmm-change={(e: CustomEvent<MmValueDetail>) =>
							(draft.concurrency = e.detail.value as Concurrency)}
					>
						<mm-radio value="coalesce">{m.agents_concurrency_coalesce()}</mm-radio>
						<mm-radio value="queue">{m.agents_concurrency_queue()}</mm-radio>
						<mm-radio value="ignore">{m.agents_concurrency_ignore()}</mm-radio>
					</mm-radio-group>
				</div>

				<mm-disclosure summary={m.agents_more_options()} open={!!errors.queueLimit}>
					<mm-description-list layout="stacked">
						<mm-description term={m.agents_more_same_problem()}>
							{sameProblemWords(draft.on.kind, draft.on.plugin)}
						</mm-description>
						<mm-description term={m.agents_more_queue()}>
							<mm-number-field
								label={m.agents_more_queue()}
								hide-label
								min={1}
								max={QUEUE_MAX}
								value={draft.queueLimit}
								error={errors.queueLimit ?? ''}
								help={m.agents_more_queue_help()}
								style="inline-size: 8rem"
								onmm-input={(e: CustomEvent<MmValueDetail>) => (draft.queueLimit = e.detail.value)}
							></mm-number-field>
						</mm-description>
						<mm-description term={m.agents_more_hold()}>
							{m.agents_more_hold_value({ count: FLOOD_THRESHOLD })}
						</mm-description>
						<mm-description term={m.agents_more_raw()}>
							<span class="raws">
								{#each draft.on.events as event (event)}<code class="raw">{event}</code>{/each}
							</span>
						</mm-description>
						<mm-description term={m.agents_more_sample()}>
							<pre class="sample"><code
									>{sampleEvent(draft.on.kind, draft.on.plugin, draft.on.events[0] ?? '')}</code
								></pre>
						</mm-description>
					</mm-description-list>
				</mm-disclosure>
			{/if}
		</section>
	{/if}

	{#if draft.when !== 'manual' && (draft.when !== 'event' || (draft.on.kind && !changing))}
		<section class="summary" aria-labelledby="when-summary">
			<h3 id="when-summary" class="sub">{m.agents_when_summary()}</h3>
			<mm-description-list>
				{#each summary as row (row.term)}
					<mm-description term={row.term}>{row.value}</mm-description>
				{/each}
			</mm-description-list>
		</section>
	{/if}
</div>

<style>
	.when {
		display: grid;
		gap: var(--space-6);
	}
	.quiet {
		margin: 0;
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.sub {
		margin: 0;
		padding: 0;
		color: var(--mm-text);
		font: var(--text-label);
	}
	.row {
		display: flex;
		align-items: flex-end;
		flex-wrap: wrap;
		gap: var(--space-3);
	}
	.next {
		display: inline-flex;
		align-items: baseline;
		gap: var(--space-2);
		margin: 0;
		color: var(--mm-text-2);
		font: var(--text-dense);
		font-variant-numeric: tabular-nums;
	}
	.groups {
		display: grid;
		gap: var(--space-4);
	}
	.group {
		display: grid;
		gap: var(--space-1);
	}
	.chosen {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		min-block-size: var(--control-h, 36px);
	}
	.chosen-name {
		font-weight: 600;
	}
	.part {
		display: grid;
		gap: var(--space-2);
		margin: 0;
		padding: 0;
		border: 0;
		min-inline-size: 0;
	}
	.events,
	.refused {
		display: grid;
		gap: var(--space-2);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.events li {
		display: flex;
		align-items: baseline;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
	}
	.refused li {
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	/* The identifier is a quiet aside to the sentence, not a code chip */
	.raw {
		padding: 0;
		background: none;
		color: var(--mm-text-3);
		font: var(--text-mono-dense);
	}
	.raws {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
	}
	.event-line {
		margin: 0;
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.chip-editor {
		padding: var(--space-3) var(--space-4);
		border-inline-start: 2px solid var(--mm-rule);
	}
	.indent {
		margin-inline-start: var(--space-6);
	}
	.matcher {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 10rem minmax(0, 1fr) auto;
		gap: var(--space-2);
		align-items: start;
	}
	.sample {
		margin: 0;
		padding: var(--space-3);
		overflow-x: auto;
		border-radius: var(--radius-sm);
		background: var(--mm-sunken);
		font: var(--text-mono-dense);
	}
	.summary {
		display: grid;
		gap: var(--space-2);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
	@media (max-width: 40rem) {
		.matcher {
			grid-template-columns: 1fr;
		}
	}
</style>
