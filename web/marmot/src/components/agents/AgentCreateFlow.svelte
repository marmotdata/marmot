<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, isLimitExceeded, toasts } from '#lib/stores/toast.ts';
	import { useUnsavedChangesGuard } from '#lib/utils/unsavedChanges.svelte.ts';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import {
		createAgent,
		draftAgent,
		listEventSources,
		listServedSources,
		runAgentNow,
		AgentFieldsError
	} from '#lib/agents/api.ts';
	import { blueprints, type Blueprint } from '#lib/agents/blueprints.ts';
	import {
		draftErrorsFrom,
		draftFromProposal,
		emptyDraft,
		inputFromDraft,
		partOf,
		validateDraft,
		type DraftErrors,
		type AgentDraft
	} from '#lib/agents/draft.ts';
	import { triggerSummary } from '#lib/agents/format.ts';
	import { guidanceText, redraft, timeZone, type DraftAnswer } from '#lib/agents/redraft.ts';
	import type { StepPart } from '#lib/agents/steps.ts';
	import {
		forgetReports,
		runnerSources,
		servedNames,
		type RunnerSource
	} from '#lib/agents/served.ts';
	import { popularTables, type AgentTable } from '#lib/agents/tables.ts';
	import { isGenericWebhook } from '#lib/agents/events.ts';
	import { loadModels, noModels } from '#lib/agents/models.ts';
	import { needsSwitchingOn } from '#lib/agents/switching.ts';
	import type {
		EventSource,
		AgentCapabilities,
		AgentDraftProposal,
		AgentDraftQuestion
	} from '#lib/agents/api.ts';
	import ConnectSourceNote from './ConnectSourceNote.svelte';
	import DraftComposer from './DraftComposer.svelte';
	import DraftNotes from './DraftNotes.svelte';
	import ModelField from './ModelField.svelte';
	import ReportsToField from './ReportsToField.svelte';
	import SwitchOnNote from './SwitchOnNote.svelte';
	import JobFields from './JobFields.svelte';
	import ReadyMadeAgents from './ReadyMadeAgents.svelte';
	import AgentHeadline from './AgentHeadline.svelte';
	import AgentPermissions from './AgentPermissions.svelte';
	import AgentSteps from './AgentSteps.svelte';
	import WhenFields from './WhenFields.svelte';

	// Making an agent starts from what it should do, in the person's words: the model proposes the whole agent from that, and the proposal is one page that leads with its name, its words in the same box, the agent in a sentence and its steps in the order they happen (what starts it, what it looks at, what it may change, how it tells you), then the questions that block it, every part changeable before anything is saved. Changed words draft the steps again, so what is created always says what its steps show. Ready-made agents and "Set up manually" open the same page without a model. Changes are always listed with their approvals: nothing the agent may change is folded away.
	let {
		capabilities,
		cancelHref,
		oncancel,
		preset = {},
		blueprintId = ''
	}: {
		capabilities: AgentCapabilities;
		cancelHref: string;
		/** Cancels in place, where the flow sits on the page Cancel would go to. */
		oncancel?: () => void;
		/** Starting values, such as words typed on another page. */
		preset?: Partial<AgentDraft>;
		/** A ready-made agent to start from, by id, as the Agents page's starters link here. One this instance cannot offer leaves the start page as it is. */
		blueprintId?: string;
	} = $props();

	type Proposed = Pick<
		AgentDraftProposal,
		'assumptions' | 'questions' | 'dropped' | 'model_warning'
	>;

	// A preset that says when is a whole agent already, so it opens on the proposal page
	let phase = $state<'describe' | 'review'>(untrack(() => (preset.when ? 'review' : 'describe')));
	let description = $state(untrack(() => preset.prompt ?? ''));
	let draft = $state<AgentDraft>(untrack(() => ({ ...emptyDraft(), ...preset })));
	let initial = $state(untrack(() => JSON.stringify(inputFromDraft(draft))));
	let proposed = $state<Proposed | null>(null);
	/** The words the steps were built from. A whole agent preset already matches its own words, so creating it is one press rather than a redraft first. */
	let applied = $state(untrack(() => (preset.when ? (preset.prompt ?? '') : '')));
	/** The steps the last Update changed, marked until the next edit. */
	let updated = $state<StepPart[]>([]);
	let drafting = $state(false);
	let draftError = $state('');
	let fellBack = $state(false);
	type Part = StepPart;
	/** The step whose editor is open in its panel; one at a time. */
	let openPart = $state<Part | ''>('');
	let errors = $state<DraftErrors>({});
	let saving = $state<'' | 'save' | 'try'>('');
	let error = $state('');
	let done = false;
	let eventSources = $state<EventSource[] | null>(null);
	let runners = $state<RunnerSource[]>([]);
	/** Each served source's plugin, for logos. */
	let sourcePlugins = $state<Record<string, string>>({});
	/** What the person answered across redrafts, so each redraft keeps the earlier answers. */
	let answers = $state<DraftAnswer[]>([]);
	let runnersLoaded = $state(false);
	let tables = $state<AgentTable[]>([]);
	let tablesLoaded = $state(false);
	let heading = $state<HTMLElement | null>(null);

	let canAct = $derived(!!capabilities.actions);
	// Changed words are drafted again where there is a model to draft with; otherwise they are saved as written
	let canDraft = $derived(!!capabilities.model);
	let pending = $derived(canDraft && draft.prompt.trim() !== applied.trim());
	// What it reads or changes can be edited once some source's tools run here, or the draft already uses one
	let canEditUses = $derived(canAct && (runners.length > 0 || draft.actions.length > 0));
	let canSetUpAlerts = $derived(holdsAtRoot($myAccess, 'tasks:manage') && $myAccess.admin);
	let models = $state(noModels);
	let offers = $derived(blueprints(eventSources ?? [], runners, tables, sourcePlugins));
	let startLoaded = $derived(runnersLoaded && tablesLoaded);
	let needs = $derived(needsSwitchingOn(draft, runners, eventSources));
	// The starter is applied once, when what it is built from has loaded; after that the person's choices stand
	let blueprintApplied = $state(untrack(() => !blueprintId));

	$effect(() => {
		if (blueprintApplied || !startLoaded) return;
		blueprintApplied = true;
		const found = untrack(() => offers.find((b) => b.id === blueprintId));
		if (found) untrack(() => useBlueprint(found));
	});

	let alertStarted = $derived(
		draft.when === 'event' &&
			(draft.on.kind === 'plugin' || draft.on.kind === 'alert') &&
			!isGenericWebhook(draft.on)
	);
	let writes = $derived(draft.actions.filter((b) => b.risk > 0));
	let isDirty = $derived(
		phase === 'review'
			? JSON.stringify(inputFromDraft(draft)) !== initial
			: !!description.trim() && description !== (preset.prompt ?? '')
	);
	let whenSaved = $derived(triggerSummary(inputFromDraft(draft).trigger));
	// The schedule is saved in UTC; that is worth a look only where UTC is not the person's time
	let zoneDiffers = $derived(
		!!draft.whenWords && draft.when !== 'manual' && new Date().getTimezoneOffset() !== 0
	);
	let questions = $derived<AgentDraftQuestion[]>(proposed?.questions ?? []);
	let assumptions = $derived(proposed?.assumptions ?? []);
	let dropped = $derived(proposed?.dropped ?? []);

	const unsavedGuard = useUnsavedChangesGuard(() => !done && !saving && isDirty);

	onMount(() => {
		forgetReports();
		loadModels().then((found) => (models = found));
		// Ready-made agents about data are written around the tables this person queries most
		popularTables()
			.then((found) => (tables = found))
			.catch(() => {})
			.finally(() => (tablesLoaded = true));
		const sources = listEventSources().catch(() => [] as EventSource[]);
		sources.then((found) => (eventSources = found));
		if (!canAct) {
			sources.finally(() => (runnersLoaded = true));
			return;
		}
		Promise.all([listServedSources().catch(() => null), sources])
			.then(([listed, found]) => {
				const plugins: Record<string, string> = {};
				for (const s of listed ?? []) if (s.plugin) plugins[s.name] = s.plugin;
				for (const s of found)
					if (s.kind === 'plugin' && s.plugin)
						for (const i of s.instances) plugins[i.name] ??= s.plugin;
				sourcePlugins = plugins;
				return runnerSources(servedNames(listed ? listed.map((s) => s.name) : null, found));
			})
			.then((found) => (runners = found))
			.catch(() => {})
			.finally(() => (runnersLoaded = true));
	});

	async function review(next: AgentDraft, from: Proposed | null, openWhen = false) {
		draft = next;
		initial = JSON.stringify(inputFromDraft(next));
		applied = next.prompt;
		updated = [];
		proposed = from;
		openPart = openWhen ? 'when' : '';
		errors = {};
		error = '';
		phase = 'review';
		await tick();
		heading?.focus();
	}

	async function makeDraft() {
		const text = description.trim();
		if (drafting) return;
		if (!text) {
			draftError = m.agents_error_prompt_required();
			return;
		}
		drafting = true;
		draftError = '';
		try {
			const proposal = await draftAgent({
				description: text,
				guidance: guidanceText(answers) || undefined,
				time_zone: timeZone() || undefined
			});
			fellBack = false;
			await review(draftFromProposal(proposal), proposal);
		} catch (err) {
			// A refusal the person can act on is said where they wrote; anything else leaves them setting it up themselves
			if (err instanceof ApiError && (err.status === 400 || err.status === 429)) {
				draftError = err.message;
			} else {
				fellBack = true;
				await setUpYourself();
			}
		} finally {
			drafting = false;
		}
	}

	/** Drafts the agent again from its changed words, starting from the agent as it stands, and marks the steps that changed. */
	async function update() {
		if (drafting || saving) return;
		if (!draft.prompt.trim()) {
			errors = { prompt: m.agents_error_prompt_required() };
			return;
		}
		drafting = true;
		draftError = '';
		try {
			const result = await redraft(draft, answers);
			draft = result.draft;
			applied = result.draft.prompt;
			proposed = result.proposal;
			updated = result.updated;
			fellBack = false;
			openPart = '';
			errors = {};
			error = '';
		} catch (err) {
			draftError =
				err instanceof ApiError && (err.status === 400 || err.status === 429)
					? err.message
					: m.agents_update_failed();
		} finally {
			drafting = false;
		}
	}

	function answer(question: string, given: string) {
		answers = [...answers.filter((a) => a.question !== question), { question, answer: given }];
		update();
	}

	/** The marks stay until the person changes something. */
	function edited() {
		updated = [];
		draftError = '';
	}

	/** A new description starts over: earlier answers were to its questions. */
	function startDraft() {
		answers = [];
		makeDraft();
	}

	function setUpYourself() {
		return review({ ...emptyDraft(), prompt: description.trim() }, null, true);
	}

	function useBlueprint(blueprint: Blueprint) {
		fellBack = false;
		review({ ...blueprint.draft }, null, !!blueprint.needsWhen);
	}

	function togglePart(part: Part) {
		if (openPart === part) {
			openPart = '';
			return;
		}
		openPart = part;
		updated = [];
		// The model's words stop being true as soon as the timing can change
		if (part === 'when') draft.whenWords = undefined;
	}

	// Opens the part with a problem, so the person lands where it is fixed
	function openErrors() {
		const keys = Object.keys(errors);
		const binding = keys.find((key) => partOf(key) === 'may');
		if (keys.some((key) => partOf(key) === 'when')) openPart = 'when';
		else if (keys.includes('model')) openPart = 'model';
		else if (keys.includes('reportsTo')) openPart = 'results';
		else if (binding)
			openPart =
				(draft.actions[Number(binding.split('.')[1])]?.risk ?? 1) > 0 ? 'changes' : 'reads';
	}

	async function reloadEventSources() {
		eventSources = await listEventSources().catch(() => eventSources);
	}

	async function save(tryIt: boolean) {
		// A second press while one save is under way would create the agent twice
		if (saving) return;
		// Words the steps do not show yet are never saved: they are drafted first
		if (pending) {
			update();
			return;
		}
		error = '';
		errors = validateDraft(draft, capabilities, eventSources);
		if (Object.keys(errors).length) {
			openErrors();
			return;
		}
		saving = tryIt ? 'try' : 'save';
		try {
			const saved = await createAgent(inputFromDraft(draft));
			done = true;
			toasts.success(m.agents_created_toast({ name: saved.name }));
			if (tryIt) {
				const run = await runAgentNow(saved.id).catch(() => null);
				if (run?.id) {
					goto(resolve('/agents/[id]/runs/[runId]', { id: saved.id, runId: run.id }));
					return;
				}
			}
			goto(resolve('/agents/[id]', { id: saved.id }));
		} catch (err) {
			const refused = err instanceof AgentFieldsError ? draftErrorsFrom(err.fields) : {};
			if (Object.keys(refused).length) {
				errors = refused;
				openErrors();
				return;
			}
			error =
				err instanceof AgentFieldsError
					? err.fields[0].message
					: err instanceof Error
						? err.message
						: m.agents_error_create();
			if (err instanceof ApiError && isLimitExceeded(err)) toasts.warning(error);
		} finally {
			saving = '';
		}
	}

	function onSubmit(e: Event) {
		e.preventDefault();
		if (phase === 'review') save(false);
		else startDraft();
	}
</script>

<form class="flow" class:wide={phase === 'describe'} novalidate onsubmit={onSubmit}>
	{#if phase === 'describe'}
		<!-- The page title is the only heading above the box; its label asks the question, and setting up manually sits in its bar beside Draft agent -->
		<DraftComposer
			bind:value={description}
			error={draftError}
			{drafting}
			onsubmit={startDraft}
			onmanual={setUpYourself}
		/>

		{#if !startLoaded || !blueprintApplied}
			<mm-skeleton loading count={3}></mm-skeleton>
		{:else}
			<ReadyMadeAgents {offers} onpick={useBlueprint} />
		{/if}
	{:else}
		<header class="overview" tabindex="-1" bind:this={heading}>
			<AgentHeadline bind:draft plugins={sourcePlugins} error={errors.name} story={false} />
		</header>

		<JobFields
			bind:draft
			bind:applied
			{errors}
			{tables}
			error={draftError}
			updating={drafting}
			onupdate={canDraft ? update : undefined}
			onedit={edited}
		/>

		<div class="plan">
			<AgentHeadline {draft} plugins={sourcePlugins} title={false} />
			<AgentSteps
				{draft}
				plugins={sourcePlugins}
				{alertStarted}
				canChangeUses={canEditUses}
				open={openPart ? [openPart] : []}
				ontoggle={togglePart}
				{updated}
				{models}
				modelWarning={proposed?.model_warning}
				savedAs={zoneDiffers ? m.agents_draft_saved_as({ when: whenSaved }) : ''}
			>
				{#snippet editor(part: Part)}
					{#if part === 'when'}
						<WhenFields
							bind:draft
							sources={eventSources}
							{canSetUpAlerts}
							{errors}
							onsourceschange={reloadEventSources}
						/>
					{:else if part === 'model'}
						<ModelField bind:value={draft.modelConnectionId} {models} error={errors.model} />
					{:else}
						{#if part === 'results'}
							<ReportsToField bind:value={draft.reportsTo} error={errors.reportsTo} />
						{/if}
						{#if part !== 'results' || canEditUses}
							<AgentPermissions
								bind:bindings={draft.actions}
								{runners}
								plugins={sourcePlugins}
								{alertStarted}
								{errors}
								show={part === 'reads' ? 'reads' : 'changes'}
							/>
						{/if}
					{/if}
				{/snippet}
			</AgentSteps>
		</div>
		{#if !canEditUses && canAct}
			<ConnectSourceNote />
		{/if}

		<SwitchOnNote {needs} />

		{#if fellBack}
			<mm-callout tone="warning" compact heading={m.agents_draft_fell_back()}></mm-callout>
		{/if}

		<DraftNotes {questions} {assumptions} {dropped} {drafting} onanswer={answer} />
		<div class="mm-visually-hidden" role="status">
			{drafting ? m.agents_redrafting() : ''}
		</div>

		{#if error}
			<mm-callout tone="danger" compact heading={m.agents_error_create()}>{error}</mm-callout>
		{:else if Object.keys(errors).length && !errors.name}
			<mm-callout tone="danger" compact>{m.agents_error_fix_fields()}</mm-callout>
		{/if}

		<mm-text variant="dense" tone="secondary" block>{m.agents_nothing_yet()}</mm-text>
		<footer>
			<mm-button variant="ghost" href={oncancel ? undefined : cancelHref} onclick={oncancel}>
				{m.common_cancel()}
			</mm-button>
			<span class="buttons">
				<mm-button
					variant="secondary"
					icon="arrow-back"
					onclick={() => {
						draftError = '';
						phase = 'describe';
					}}
				>
					{m.common_back()}
				</mm-button>
				{#if !writes.length && !needs.length && !pending}
					<!-- An agent that cannot change anything is safe to run straight away -->
					<mm-button
						variant="secondary"
						icon="play-arrow"
						loading={saving === 'try'}
						disabled={!!saving || drafting}
						onclick={() => save(true)}
					>
						{m.agents_try_now()}
					</mm-button>
				{/if}
				<mm-button
					type="submit"
					variant={pending ? 'secondary' : 'primary'}
					loading={saving === 'save'}
					disabled={!!saving || drafting}
				>
					{pending ? m.agents_review_changes() : m.agents_create_submit()}
				</mm-button>
			</span>
		</footer>
	{/if}
</form>

<mm-confirm-dialog
	open={unsavedGuard.showConfirm}
	tone="default"
	heading={m.common_discard_prompt()}
	body={m.agents_unsaved_body()}
	confirm-label={m.common_discard()}
	cancel-label={m.common_keep_editing()}
	onmm-confirm={unsavedGuard.confirmDiscard}
	onmm-close={(e: CustomEvent<{ returnValue?: string }>) => {
		if (e.detail?.returnValue !== 'confirm') unsavedGuard.cancelDiscard();
	}}
></mm-confirm-dialog>

<style>
	.flow {
		display: grid;
		gap: var(--space-6);
		max-width: 55rem;
	}
	/* The start page keeps the composer as wide as the room the proposal leaves for reading */
	.flow.wide {
		max-width: 64rem;
	}
	.overview:focus {
		outline: none;
	}
	.overview {
		display: grid;
		gap: var(--space-3);
	}
	/* The agent in one sentence, then its steps */
	.plan {
		display: grid;
		gap: var(--space-4);
	}
	footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: var(--space-3);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
	.buttons {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
