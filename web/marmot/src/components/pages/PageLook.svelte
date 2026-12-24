<script lang="ts">
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { onMount, tick } from 'svelte';
	import { getBrand, PageError, readBrand, setBrand, type PagePart } from '#lib/pages/api.ts';
	import {
		asColor,
		isColor,
		logoFromFile,
		logoFromSvg,
		type Brand,
		type BrandFont,
		type BrandFound,
		type BrandLogo
	} from '#lib/pages/brand.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { useUnsavedChangesGuard } from '#lib/utils/unsavedChanges.svelte.ts';
	import PageBody from './PageBody.svelte';
	import PageBrand from './PageBrand.svelte';

	// The look every page has. Marmot takes it from the company's website and shows a page in it, and nothing changes until someone saves it. Its parts can be chosen by hand behind Adjust.
	interface Look {
		color: string;
		font: BrandFont;
		logo?: BrandLogo;
	}
	const plain: Look = { color: '', font: 'sans' };
	let now = $state<Look | null>(null);
	let next = $state<Look>({ ...plain });
	let found = $state<BrandFound | null>(null);
	let address = $state('');
	/** The likely address of the company's website, to begin with. */
	let likely = $state('');
	let adjusting = $state(false);
	/** Whether the parts are chosen by hand from the start, so that the field for the website stays above them. */
	let byHand = $state(false);
	/** Whether someone asked for another look than the one that is set. */
	let changing = $state(false);
	/** The colour that came with a chosen logo and leaves with it, whether the logo has none, and whether someone chose a colour, which no logo replaces. */
	let brought = $state('');
	let grey = $state(false);
	let chosen = false;
	let busy = $state<'' | 'read' | 'save'>('');
	let failed = $state<PageError | null>(null);
	let unread = $state('');
	let refused = $state<{ for: 'logo' | 'color' | 'save'; text: string } | null>(null);
	let preview = $state<HTMLElement | null>(null);
	let website = $state<HTMLElement | null>(null);
	let picker = $state<HTMLInputElement | null>(null);
	const fieldsId = $props.id();

	const asError = (err: unknown) => (err instanceof PageError ? err : new PageError('failed'));
	const lookOf = (brand: Brand): Look => ({
		color: brand.color ?? '',
		font: brand.font ?? 'sans',
		logo: brand.logo
	});
	const brandOf = (look: Look): Brand => ({
		color: isColor(asColor(look.color)) ? asColor(look.color) : undefined,
		font: look.font === 'sans' ? undefined : look.font,
		logo: look.logo
	});
	const differ = (a: Look, b: Look) =>
		a.color !== b.color || a.font !== b.font || a.logo?.image !== b.logo?.image;
	const changed = $derived(!!now && differ(now, next));
	/** Whether a look that nobody saved yet is on show. */
	const proposed = $derived(!!found || changed);
	/** Whether it asks for the website: until there is a look, and when another is wanted. It stays while the fields below it are used. */
	const asks = $derived(
		!!now && !found && (!changed || byHand || changing) && (changing || !differ(now, plain))
	);
	/** Where the look on show was read, or what it lacks. */
	const said = $derived.by(() => {
		if (!found) return grey && next.logo && !next.color ? m.settings_pages_brand_grey() : '';
		const { host } = found;
		if (!found.logos.length) return m.settings_pages_brand_no_logo({ host });
		return found.colors.length
			? m.settings_pages_brand_read_from({ host })
			: m.settings_pages_brand_no_color({ host });
	});
	const guard = useUnsavedChangesGuard(() => changed);

	const sample: PagePart[] = [
		{ kind: 'words', text: m.settings_pages_brand_sample_words() },
		{
			kind: 'result',
			result: {
				source: '',
				statement: '',
				columns: [m.settings_pages_brand_sample_column(), m.settings_pages_brand_sample_value()],
				rows: [
					['Leeds', '412'],
					['Hull', '268'],
					['York', '197']
				],
				row_count: 3,
				basis: m.settings_pages_brand_sample_basis(),
				chart: {
					kind: 'bar',
					x: m.settings_pages_brand_sample_column(),
					y: m.settings_pages_brand_sample_value(),
					rows: [
						['Leeds', '412'],
						['Hull', '268'],
						['York', '197']
					]
				}
			}
		}
	];

	onMount(load);

	async function load() {
		failed = null;
		try {
			const set = await getBrand();
			now = lookOf(set);
			next = { ...now };
			address = likely = set.website ?? '';
		} catch (err) {
			failed = asError(err);
		}
	}

	/** Shows the look once it is there, as the button that was pressed is gone. */
	async function show() {
		await tick();
		preview?.focus({ preventScroll: true });
	}

	/** Puts the cursor in the field for the website. */
	async function ask() {
		await tick();
		website?.focus();
	}

	async function read(e: Event) {
		e.preventDefault();
		if (busy) return;
		if (!address.trim()) {
			unread = m.pages_error_address();
			return;
		}
		busy = 'read';
		unread = '';
		try {
			const it = await readBrand(address);
			const drawn = it.svg && (await logoFromSvg(it.svg));
			if (drawn) it.logos.unshift(drawn.logo);
			if (!it.logos.length && !it.colors.length) {
				unread = m.settings_pages_brand_nothing({ host: it.host });
				return;
			}
			found = it;
			next = { color: it.colors[0] ?? '', font: it.font ?? 'sans', logo: it.logos[0] };
			refused = null;
			chosen = false;
			await show();
		} catch (err) {
			unread = asError(err).message;
		} finally {
			busy = '';
		}
	}

	/** Takes a logo someone chose or dropped, with its colour unless one was chosen already. A logo without one leaves the colour as it is. */
	async function take(file: File | undefined) {
		if (!file || busy) return;
		const it = await logoFromFile(file);
		if (!it) {
			refused = {
				for: 'logo',
				text: file.type === 'image/svg+xml' ? m.pages_error_logo_svg() : m.pages_error_logo()
			};
			return;
		}
		const first = asks && !adjusting;
		if (first) byHand = false;
		refused = null;
		next.logo = it.logo;
		grey = !it.color;
		if (it.color ? !chosen : next.color === brought) next.color = brought = it.color ?? '';
		if (first) await show();
	}

	function choose(e: Event & { currentTarget: HTMLInputElement }) {
		const file = e.currentTarget.files?.[0];
		e.currentTarget.value = '';
		void take(file);
	}

	function drop(e: DragEvent) {
		if (!e.dataTransfer?.types.includes('Files')) return;
		// Or the browser leaves the page for the file
		e.preventDefault();
		if (e.type === 'drop') void take(e.dataTransfer.files[0]);
	}

	async function set(look: Look, done: string) {
		busy = 'save';
		refused = null;
		try {
			now = lookOf(await setBrand(brandOf(look)));
			close();
			address = likely;
			toasts.success(done);
			await (differ(now, plain) ? show() : ask());
		} catch (err) {
			const error = asError(err);
			refused = { for: 'save', text: error.message };
		} finally {
			busy = '';
		}
	}

	function recolor(color: string) {
		next.color = color;
		chosen = !!color;
		if (refused?.for === 'color') refused = null;
	}

	async function save() {
		if (busy) return;
		if (next.color && !isColor(asColor(next.color))) {
			refused = { for: 'color', text: m.pages_error_brand() };
			adjusting = true;
			return;
		}
		await set(
			next,
			differ(next, plain) ? m.settings_pages_brand_saved() : m.settings_pages_brand_removed()
		);
	}

	async function remove() {
		const ok = await MmConfirmDialog.confirm({
			heading: m.settings_pages_brand_remove_heading(),
			body: m.settings_pages_brand_remove_body(),
			confirmLabel: m.common_remove()
		});
		if (ok) await set(plain, m.settings_pages_brand_removed());
	}

	/** Goes back to the look that is set, whatever was read or chosen. */
	function close() {
		if (now) next = { ...now };
		found = refused = null;
		unread = '';
		adjusting = changing = byHand = grey = chosen = false;
		brought = '';
	}

	async function cancel() {
		const set = !!now && differ(now, plain);
		close();
		await (set ? show() : ask());
	}
</script>

<!-- A logo can be dropped anywhere on the page, as a miss would have the browser open the file instead -->
<svelte:window ondragover={drop} ondrop={drop} />

<mm-section heading={m.settings_pages_brand()} description={m.settings_pages_brand_description()}>
	{#if failed}
		<mm-callout tone="danger" heading={m.settings_pages_brand_error()}>
			{failed.message}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if !now}
		<mm-skeleton loading count={2}></mm-skeleton>
	{:else}
		<div class="look">
			<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- the browser's file picker, opened by the button above -->
			<input
				bind:this={picker}
				type="file"
				accept="image/png,image/jpeg,image/webp,image/gif,image/svg+xml"
				hidden
				onchange={choose}
			/>
			{#if asks}
				<form class="address" onsubmit={read}>
					<mm-text-field
						bind:this={website}
						label={m.settings_pages_brand_address()}
						inputmode="url"
						autocomplete="off"
						value={address}
						error={unread}
						onmm-input={(e: CustomEvent<{ value: string }>) => (address = e.detail.value)}
					></mm-text-field>
					<mm-button type="submit" loading={busy === 'read'}>
						{m.settings_pages_brand_read()}
					</mm-button>
				</form>
			{/if}

			{#if !asks || adjusting || changing || proposed}
				<div class="work" class:two={adjusting}>
					<section
						class="shown"
						aria-label={m.settings_pages_brand()}
						bind:this={preview}
						tabindex="-1"
					>
						<!-- A picture of a page: nothing on it is there to be used -->
						<div class="sample" inert>
							<PageBrand brand={brandOf(next)}>
								<mm-page-header heading={m.settings_pages_brand_sample_title()}></mm-page-header>
								<PageBody parts={sample} />
							</PageBrand>
						</div>
						{#if said}
							<mm-text variant="caption" tone="secondary" block>{said}</mm-text>
						{/if}
					</section>
					{#if adjusting}
						<div class="fields" id={fieldsId}>
							<div class="field">
								<mm-text variant="label" block>{m.settings_pages_brand_logo()}</mm-text>
								<div class="row">
									{#each found?.logos ?? [] as logo, i (i)}
										<mm-button
											variant={next.logo?.image === logo.image ? 'secondary' : 'ghost'}
											pressed={next.logo?.image === logo.image ? 'true' : 'false'}
											onclick={() => (next.logo = logo)}
										>
											<img
												class="mark"
												class:on-light={logo.lost_on_light}
												class:on-dark={logo.lost_on_dark}
												src={logo.image}
												alt={m.settings_pages_brand_found_logo({
													number: i + 1,
													host: found?.host ?? ''
												})}
											/>
										</mm-button>
									{/each}
									{#if next.logo && !found?.logos.some((l) => l.image === next.logo?.image)}
										<img
											class="mark"
											class:on-light={next.logo.lost_on_light}
											class:on-dark={next.logo.lost_on_dark}
											src={next.logo.image}
											alt={m.pages_brand_logo()}
										/>
									{/if}
									<mm-button icon="upload" onclick={() => picker?.click()}>
										{m.settings_pages_brand_choose()}
									</mm-button>
									{#if next.logo}
										<mm-button variant="ghost" onclick={() => (next.logo = undefined)}>
											{m.common_remove()}
										</mm-button>
									{/if}
								</div>
								{#if found?.svg_logo && !next.logo}
									<mm-text variant="caption" tone="secondary" block>
										{m.settings_pages_brand_svg({ host: found.host })}
									</mm-text>
								{/if}
								{#if refused?.for === 'logo'}
									<mm-callout tone="danger" urgent>{refused.text}</mm-callout>
								{/if}
							</div>

							<div class="field">
								<div class="row color">
									<mm-text-field
										label={m.settings_pages_brand_color()}
										mono
										autocomplete="off"
										value={next.color}
										error={refused?.for === 'color' ? refused.text : ''}
										onmm-input={(e: CustomEvent<{ value: string }>) => recolor(e.detail.value)}
									></mm-text-field>
									<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- the library has no colour picker -->
									<input
										type="color"
										aria-label={m.settings_pages_brand_color_pick()}
										value={isColor(asColor(next.color)) ? asColor(next.color) : '#808080'}
										oninput={(e) => recolor(e.currentTarget.value)}
									/>
								</div>
								{#if found && found.colors.length > 1}
									<div class="row">
										{#each found.colors as color (color)}
											<mm-button
												size="sm"
												variant={next.color === color ? 'secondary' : 'ghost'}
												pressed={next.color === color ? 'true' : 'false'}
												onclick={() => recolor(color)}
											>
												<span class="swatch" style="--swatch: {color}"></span>
												{color}
											</mm-button>
										{/each}
									</div>
								{/if}
							</div>

							<div class="field">
								<mm-segmented-control
									label={m.settings_pages_brand_font()}
									value={next.font}
									onmm-change={(e: CustomEvent<{ value: string }>) =>
										(next.font = e.detail.value as BrandFont)}
								>
									<mm-segment value="sans">{m.settings_pages_brand_font_sans()}</mm-segment>
									<mm-segment value="serif">{m.settings_pages_brand_font_serif()}</mm-segment>
									<mm-segment value="mono">{m.settings_pages_brand_font_mono()}</mm-segment>
								</mm-segmented-control>
							</div>
						</div>
					{/if}
				</div>
			{/if}

			{#if refused?.for === 'save' || (refused?.for === 'logo' && !adjusting)}
				<mm-callout tone="danger" urgent>{refused.text}</mm-callout>
			{/if}
			<div class="row" class:apart={asks}>
				{#if proposed}
					<mm-button variant="primary" loading={busy === 'save'} onclick={save}>
						{m.common_save()}
					</mm-button>
				{/if}
				{#if proposed || changing || byHand}
					<mm-button disabled={busy !== ''} onclick={cancel}>{m.common_cancel()}</mm-button>
				{/if}
				{#if asks && !adjusting}
					<mm-button variant="text" disabled={busy !== ''} onclick={() => picker?.click()}>
						{m.settings_pages_brand_by_logo()}
					</mm-button>
				{/if}
				{#if changing || byHand}
					<!-- Everything is open then -->
				{:else if proposed || asks}
					<mm-button
						variant={asks ? 'text' : 'ghost'}
						expanded={adjusting ? 'true' : 'false'}
						controls={adjusting ? fieldsId : undefined}
						disabled={busy !== ''}
						onclick={() => {
							byHand = asks;
							adjusting = !adjusting;
							// The button that was pressed is gone then
							if (byHand) void show();
						}}
					>
						{proposed ? m.settings_pages_brand_adjust() : m.settings_pages_brand_by_hand()}
					</mm-button>
				{:else}
					<mm-button
						disabled={busy !== ''}
						onclick={() => {
							changing = adjusting = true;
							void ask();
						}}
					>
						{m.settings_pages_brand_change()}
					</mm-button>
					<mm-button variant="ghost" loading={busy === 'save'} onclick={remove}>
						{m.common_remove()}
					</mm-button>
				{/if}
			</div>
		</div>
	{/if}
</mm-section>

<mm-confirm-dialog
	open={guard.showConfirm}
	heading={m.common_discard_prompt()}
	body={m.pages_unsaved_body()}
	confirm-label={m.common_discard()}
	cancel-label={m.common_keep_editing()}
	onmm-confirm={guard.confirmDiscard}
	onmm-close={(e: CustomEvent<{ returnValue?: string }>) => {
		if (e.detail?.returnValue !== 'confirm') guard.cancelDiscard();
	}}
></mm-confirm-dialog>

<style>
	.look {
		display: grid;
		gap: var(--space-6);
		min-inline-size: 0;
	}
	.field {
		display: grid;
		gap: var(--space-2);
		justify-items: start;
		min-inline-size: 0;
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.apart {
		column-gap: var(--space-4);
	}
	.address {
		display: grid;
		grid-template-columns: minmax(0, 28rem) auto;
		justify-content: start;
		gap: var(--space-2);
	}
	/* The button stands beside the field itself, which has its label above it */
	.address mm-button,
	.color input {
		/* design-check-allow raw-length: the height of the label and its gap, which no token holds */
		margin-block-start: calc(var(--space-5) + var(--space-1) + 2px);
	}
	.color {
		flex-wrap: nowrap;
		align-items: start;
	}
	.color mm-text-field {
		min-inline-size: 0;
	}
	.color input {
		inline-size: var(--control-h);
		block-size: var(--control-h);
		padding: 0;
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-sm);
		background: none;
		cursor: pointer;
	}
	.swatch {
		display: inline-block;
		inline-size: var(--space-3);
		block-size: var(--space-3);
		margin-inline-end: var(--space-1);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-sm);
		background: var(--swatch);
	}
	.mark {
		--ground: transparent;
		max-inline-size: 8rem;
		max-block-size: 1.5rem;
		background: var(--ground);
		box-shadow: 0 0 0 var(--space-1) var(--ground);
	}
	.mark.on-light {
		--ground: light-dark(var(--mm-text), transparent);
	}
	.mark.on-dark {
		--ground: light-dark(transparent, var(--mm-text));
	}
	.mark.on-light.on-dark {
		--ground: var(--mm-text-3);
	}
	.work {
		display: grid;
		gap: var(--space-6);
		min-inline-size: 0;
	}
	.work.two {
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 22rem), 1fr));
	}
	.fields {
		display: grid;
		align-content: start;
		gap: var(--space-6);
		min-inline-size: 0;
	}
	.shown {
		display: grid;
		gap: var(--space-2);
		align-content: start;
		min-inline-size: 0;
		max-inline-size: 40rem;
	}
	.shown:focus {
		outline: none;
	}
	.sample {
		min-inline-size: 0;
		padding: var(--space-6);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-lg);
		background: var(--mm-paper);
		color: var(--mm-text);
	}
</style>
