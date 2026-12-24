<script lang="ts">
	import { onMount } from 'svelte';
	import { getBrand, PageError, readBrand, setBrand, type PagePart } from '#lib/pages/api.ts';
	import {
		asColor,
		isColor,
		logoFromFile,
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

	// The look every page has. What is chosen, or read from a web page, shows beside what pages look like now until someone saves it.
	interface Look {
		color: string;
		font: BrandFont;
		logo?: BrandLogo;
	}
	let now = $state<Look | null>(null);
	let next = $state<Look>({ color: '', font: 'sans' });
	let found = $state<BrandFound | null>(null);
	let address = $state('');
	let busy = $state<'' | 'read' | 'save'>('');
	let failed = $state<PageError | null>(null);
	let unread = $state('');
	let refused = $state<{ for: 'logo' | 'color' | 'save'; text: string } | null>(null);
	let samples = $state<HTMLElement | null>(null);
	let picker = $state<HTMLInputElement | null>(null);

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
	const changed = $derived(
		!!now &&
			(now.color !== next.color || now.font !== next.font || now.logo?.image !== next.logo?.image)
	);
	const nothing = $derived(
		!!found && !found.logos.length && !found.svg_logo && !found.colors.length && !found.font_name
	);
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
			now = lookOf(await getBrand());
			next = { ...now };
		} catch (err) {
			failed = asError(err);
		}
	}

	async function read(e: Event) {
		e.preventDefault();
		if (busy || !address.trim()) return;
		busy = 'read';
		unread = '';
		try {
			found = await readBrand(address);
			next = {
				color: found.colors[0] ?? now?.color ?? '',
				font: found.font ?? now?.font ?? 'sans',
				logo: found.logos[0] ?? now?.logo
			};
			refused = null;
		} catch (err) {
			found = null;
			unread = asError(err).message;
		} finally {
			busy = '';
		}
	}

	async function choose(e: Event & { currentTarget: HTMLInputElement }) {
		const file = e.currentTarget.files?.[0];
		e.currentTarget.value = '';
		if (!file) return;
		const logo = await logoFromFile(file);
		refused = logo
			? null
			: {
					for: 'logo',
					text: file.type === 'image/svg+xml' ? m.pages_error_logo_svg() : m.pages_error_logo()
				};
		if (logo) next.logo = logo;
	}

	async function save() {
		if (busy) return;
		if (next.color && !isColor(asColor(next.color))) {
			refused = { for: 'color', text: m.pages_error_brand() };
			return;
		}
		busy = 'save';
		refused = null;
		try {
			now = lookOf(await setBrand(brandOf(next)));
			next = { ...now };
			found = null;
			address = '';
			// The button that was pressed is gone
			samples?.focus({ preventScroll: true });
			toasts.success(m.settings_pages_brand_saved());
		} catch (err) {
			const error = asError(err);
			refused = { for: error.code === 'not_a_logo' ? 'logo' : 'save', text: error.message };
		} finally {
			busy = '';
		}
	}

	function discard() {
		if (now) next = { ...now };
		found = refused = null;
		address = unread = '';
	}
</script>

{#snippet shown(heading: string, look: Look)}
	<section class="shown" aria-label={heading || m.settings_pages_brand()}>
		{#if heading}<mm-text variant="label" block>{heading}</mm-text>{/if}
		<!-- Pictures of a page: nothing on them is there to be used -->
		{#each ['light', 'dark'] as theme (theme)}
			<div class="sample {theme}" data-theme={theme} inert>
				<PageBrand brand={brandOf(look)}>
					<mm-page-header heading={m.settings_pages_brand_sample_title()}></mm-page-header>
					<PageBody parts={sample} />
				</PageBrand>
			</div>
		{/each}
	</section>
{/snippet}

<mm-section heading={m.settings_pages_brand()} description={m.settings_pages_brand_description()}>
	{#if failed}
		<mm-callout tone="danger" heading={m.settings_pages_brand_error()}>
			{failed.message}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if !now}
		<mm-skeleton loading count={4}></mm-skeleton>
	{:else}
		<div class="look">
			<form class="address" onsubmit={read}>
				<mm-text-field
					label={m.settings_pages_brand_address()}
					help={m.settings_pages_brand_address_help()}
					placeholder={m.settings_pages_brand_address_example()}
					inputmode="url"
					autocomplete="off"
					value={address}
					error={unread}
					onmm-input={(e: CustomEvent<{ value: string }>) => (address = e.detail.value)}
				></mm-text-field>
				<mm-button type="submit" loading={busy === 'read'} disabled={busy === 'save'}>
					{m.settings_pages_brand_read()}
				</mm-button>
			</form>
			{#if found && nothing}
				<mm-callout>{m.settings_pages_brand_nothing({ host: found.host })}</mm-callout>
			{/if}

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
								alt={m.settings_pages_brand_found_logo({ number: i + 1, host: found?.host ?? '' })}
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
				<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- the browser's file picker, opened by the button above -->
				<input
					bind:this={picker}
					type="file"
					accept="image/png,image/jpeg,image/webp,image/gif,image/svg+xml"
					hidden
					onchange={choose}
				/>
				{#if found?.svg_logo}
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
						help={m.settings_pages_brand_color_help()}
						placeholder={m.settings_pages_brand_color_example()}
						mono
						autocomplete="off"
						value={next.color}
						error={refused?.for === 'color' ? refused.text : ''}
						onmm-input={(e: CustomEvent<{ value: string }>) => (next.color = e.detail.value)}
					></mm-text-field>
					<!-- eslint-disable-next-line svelte/no-restricted-html-elements -- the library has no colour picker -->
					<input
						type="color"
						aria-label={m.settings_pages_brand_color_pick()}
						value={isColor(asColor(next.color)) ? asColor(next.color) : '#808080'}
						oninput={(e) => (next.color = e.currentTarget.value)}
					/>
				</div>
				{#if found && found.colors.length > 1}
					<div class="row">
						{#each found.colors as color (color)}
							<mm-button
								size="sm"
								variant={next.color === color ? 'secondary' : 'ghost'}
								pressed={next.color === color ? 'true' : 'false'}
								onclick={() => (next.color = color)}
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
				{#if found?.font_name && !found.font_name.startsWith('Geist')}
					<mm-text variant="caption" tone="secondary" block>
						{m.settings_pages_brand_font_near({ host: found.host, name: found.font_name })}
					</mm-text>
				{/if}
			</div>

			{#if refused?.for === 'save'}
				<mm-callout tone="danger" urgent>{refused.text}</mm-callout>
			{/if}
			<div class="samples" class:two={changed} bind:this={samples} tabindex="-1">
				{@render shown(changed ? m.settings_pages_brand_now() : '', now)}
				{#if changed}{@render shown(m.settings_pages_brand_new(), next)}{/if}
			</div>
			{#if changed}
				<div class="row end">
					<mm-button variant="primary" loading={busy === 'save'} onclick={save}>
						{m.common_save()}
					</mm-button>
					<mm-button variant="ghost" disabled={busy !== ''} onclick={discard}>
						{m.common_discard()}
					</mm-button>
				</div>
			{/if}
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
	.address {
		display: grid;
		grid-template-columns: minmax(0, 28rem) auto;
		justify-content: start;
		gap: var(--space-2);
	}
	/* The button stands beside the field itself, which has its label above it and its help below */
	.address mm-button,
	.color input {
		margin-block-start: calc(var(--space-5) + var(--space-1));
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
	.samples {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 22rem), 1fr));
		gap: var(--space-6);
	}
	.samples:focus {
		outline: none;
	}
	/* In one column what is new comes first */
	@media (max-width: 900px) {
		.two .shown:last-child {
			order: -1;
		}
	}
	/* In sight while what is chosen above and shown below is compared */
	.end {
		position: sticky;
		inset-block-end: 0;
		z-index: 1;
		border-block-start: 1px solid var(--mm-rule);
		padding-block: var(--space-3);
		background: var(--mm-paper);
		/* Nothing shows between it and the edge of the screen */
		box-shadow: 0 var(--space-5) 0 var(--mm-paper);
	}
	.shown {
		display: grid;
		align-content: start;
		gap: var(--space-3);
		min-inline-size: 0;
		max-inline-size: 40rem;
	}
	.sample {
		min-inline-size: 0;
		padding: var(--space-6);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-lg);
		background: var(--mm-paper);
		color: var(--mm-text);
	}
	.light {
		color-scheme: light;
	}
	.dark {
		color-scheme: dark;
	}
</style>
