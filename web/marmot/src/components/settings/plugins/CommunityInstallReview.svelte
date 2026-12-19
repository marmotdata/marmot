<script lang="ts">
	import '@marmotdata/elements/copy-value.js';
	import { BladeSlot } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { needsReapproval } from '#lib/plugins/permissions.ts';
	import type { CommunityReview, ReviewNotice } from '#lib/plugins/community.ts';
	import PermissionDiff from './PermissionDiff.svelte';
	import PermissionList from './PermissionList.svelte';
	import TierBadge from './TierBadge.svelte';

	// Everything an administrator decides on before a community plugin runs: who publishes it, what it may do in plain words, what it cannot do and anything worth a second look. An update whose permissions grew shows only what it adds. One action approves exactly the digest and permissions shown.
	let {
		review,
		loading = false,
		error = '',
		canApprove,
		busy = false,
		onApprove,
		onClose
	}: {
		review: CommunityReview | null;
		loading?: boolean;
		error?: string;
		/** Whether the viewer may approve plugins; otherwise the blade says to ask an administrator. */
		canApprove: boolean;
		busy?: boolean;
		onApprove: () => void;
		onClose: () => void;
	} = $props();

	let update = $derived(!!review?.installed);
	let grew = $derived(needsReapproval(review?.growth));
	let blocked = $derived(review?.notices.some((n) => n.kind === 'blocked') ?? false);
	let notAllowed = $derived(review?.notices.some((n) => n.kind === 'not_allowed') ?? false);
	// The growth itself is shown as the diff, so it is not repeated as a warning
	let warnings = $derived(
		(review?.notices ?? []).filter((n) => n.kind !== 'grown' && n.kind !== 'not_allowed')
	);
	let heading = $derived(
		review
			? update
				? m.community_review_update_heading({ name: review.display_name || review.id })
				: m.community_review_heading({ name: review.display_name || review.id })
			: m.community_review_loading_heading()
	);

	function noticeText(n: ReviewNotice): string {
		switch (n.kind) {
			case 'unlisted':
				return m.community_notice_unlisted({ repository: n.value ?? '' });
			case 'new_publisher':
				return m.community_notice_new_publisher();
			case 'registry_state':
				return m.community_notice_registry_state({ state: n.value ?? '' });
			case 'registry_problem':
				return m.community_notice_registry_problem({ detail: n.detail ?? '' });
			case 'lookalike':
				return m.community_notice_lookalike({ name: n.value ?? '' });
			case 'resources_unshown':
				return m.community_notice_resources_unshown();
			case 'broad_wildcard':
				return m.community_notice_broad_wildcard({ domain: n.value ?? '' });
			case 'blocked':
				return m.community_notice_blocked({ detail: n.detail ?? '' });
			case 'downgrade':
				return m.community_notice_downgrade({
					version: review?.version ?? '',
					installed: n.value ?? ''
				});
			case 'advisory':
				return m.community_notice_advisory({ detail: n.detail ?? '' });
			default:
				return n.detail ?? n.value ?? n.kind;
		}
	}

	function handleClose(event: Event) {
		event.preventDefault();
		onClose();
	}
</script>

<BladeSlot label={heading}>
	<mm-details-blade {heading} closable onmm-close={handleClose} data-testid="community-review">
		{#if loading}
			<mm-blade-section heading={m.community_review_publisher()}>
				<mm-skeleton loading count={4}></mm-skeleton>
			</mm-blade-section>
		{:else if error || !review}
			<mm-blade-section heading={m.community_review_error_heading()}>
				<mm-callout tone="danger" compact>{error || m.community_review_error()}</mm-callout>
			</mm-blade-section>
		{:else}
			<mm-blade-section heading={m.community_review_publisher()}>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					<p class="m-0">{m.community_review_published_by({ owner: review.namespace })}</p>
					<mm-description-list>
						<mm-description term={m.community_review_repository()}>
							<a
								class="mm-link"
								href={review.repository.url}
								target="_blank"
								rel="external noopener noreferrer"
							>
								{review.repository.name}
							</a>
						</mm-description>
						<mm-description term={m.community_review_tier()}>
							<TierBadge tier={review.tier} />
						</mm-description>
						<mm-description term={m.community_review_version()}>{review.version}</mm-description>
						{#if update && review.installed}
							<mm-description term={m.community_review_replaces()}>
								{review.installed.version}
							</mm-description>
						{/if}
						<mm-description term={m.community_review_workflow()} mono>
							{review.workflow}
						</mm-description>
						<mm-description term={m.community_review_signature()}>
							<span class="mm-cluster" style="--mm-gap: var(--space-1)">
								<mm-icon name="verified" aria-hidden="true"></mm-icon>
								{m.community_review_signature_verified()}
							</span>
						</mm-description>
					</mm-description-list>
					{#if review.description}
						<mm-text block variant="dense" tone="secondary">{review.description}</mm-text>
					{/if}
				</div>
			</mm-blade-section>

			{#if warnings.length > 0}
				<mm-blade-section heading={m.community_review_warnings()}>
					<div class="mm-stack" style="--mm-gap: var(--space-2)">
						{#each warnings as n, i (i)}
							<mm-callout
								tone={n.kind === 'blocked' ? 'danger' : 'warning'}
								compact
								heading={noticeText(n)}
							></mm-callout>
						{/each}
					</div>
				</mm-blade-section>
			{/if}

			{#if update && grew}
				<mm-blade-section heading={m.community_review_whats_new()}>
					<PermissionDiff
						growth={review.growth}
						before={review.installed?.permissions.resources}
						after={review.permissions.resources}
					/>
				</mm-blade-section>
			{:else}
				<mm-blade-section heading={m.community_review_can()}>
					<PermissionList permissions={review.permissions} label={m.community_review_can()} />
				</mm-blade-section>
			{/if}

			<mm-blade-section heading={m.community_review_cannot()}>
				<mm-text block variant="dense">{m.community_review_cannot_body()}</mm-text>
			</mm-blade-section>

			<mm-blade-section heading={m.community_review_image()}>
				<div class="mm-stack" style="--mm-gap: var(--space-2)">
					<mm-copy-value label={m.community_review_image_repository()} value={review.oci_repository}
					></mm-copy-value>
					<mm-copy-value label={m.community_review_digest()} value={review.digest} truncate
					></mm-copy-value>
				</div>
			</mm-blade-section>

			<div slot="footer" class="mm-stack" style="--mm-gap: var(--space-2)">
				{#if notAllowed}
					<mm-callout tone="info" compact heading={m.community_not_allowed()}></mm-callout>
				{:else if !canApprove}
					<mm-text block variant="caption" tone="secondary">{m.community_ask_admin()}</mm-text>
				{/if}
				<mm-callout tone="warning" compact data-testid="community-notice">
					{m.community_third_party_notice()}
				</mm-callout>
				<div class="mm-cluster" style="--mm-gap: var(--space-2)">
					<mm-button
						variant="primary"
						icon="verified-user"
						loading={busy}
						disabled={busy || blocked || notAllowed || !canApprove}
						onclick={onApprove}
					>
						{update ? m.community_approve_update() : m.community_approve_install()}
					</mm-button>
				</div>
			</div>
		{/if}
	</mm-details-blade>
</BladeSlot>
