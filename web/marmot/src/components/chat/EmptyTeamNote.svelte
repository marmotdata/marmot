<script lang="ts">
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { handleApiError, toasts } from '#lib/stores/toast.ts';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { TeamRow } from '#lib/teams/types.ts';

	// Marmot answers in a channel for the people in its team, so a team with nobody in it gets no answers. Whoever may add people can join it here.
	let {
		team,
		onjoined
	}: { team: Pick<TeamRow, 'id' | 'name' | 'created_via_sso'>; onjoined: () => void } = $props();

	let joining = $state(false);
	// A team nobody is in has no owner, so only whoever manages every team may add someone
	let canAdd = $derived(holdsAtRoot($myAccess, 'teams:manage'));

	async function join() {
		const me = auth.getCurrentUserId();
		if (joining || !me) return;
		joining = true;
		try {
			const res = await fetchApi(`/teams/${encodeURIComponent(team.id)}/members`, {
				method: 'POST',
				body: JSON.stringify({ user_id: me, role: 'member' })
			});
			if (res.ok || res.status === 409) onjoined();
			else toasts.error(await handleApiError(res));
		} catch {
			toasts.error(m.teams_error_generic());
		} finally {
			joining = false;
		}
	}
</script>

<mm-callout tone="warning" compact>
	{m.chat_team_empty({ team: team.name })}
	{#if team.created_via_sso}
		{m.chat_team_empty_sso()}
	{:else if !canAdd}
		{m.chat_team_empty_ask()}
	{:else}
		<mm-button slot="actions" size="sm" icon="person-add" loading={joining} onclick={join}>
			{m.chat_team_add_me()}
		</mm-button>
	{/if}
</mm-callout>
