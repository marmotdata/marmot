<script lang="ts">
	import { resolve } from '$app/paths';
	import ActionCentre from '#components/settings/ActionCentre.svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess } from '#lib/iam/myAccess.ts';
	import { mmIcon } from '#lib/mm/index.ts';
	import { settingsGroups } from '#lib/settings/sections.ts';

	// Every section is listed to everyone; one the caller may not use says so when opened
	const groups = settingsGroups;
</script>

<mm-page-header heading={m.settings_title()}></mm-page-header>

<ActionCentre access={$myAccess} />
<div>
	{#each groups as group (group.id)}
		<mm-section heading={group.label()}>
			<mm-list>
				{#each group.items as item (item.id)}
					<mm-list-item href={resolve(item.href)} secondary={item.summary()}>
						<mm-icon slot="start" name={mmIcon(item.icon)}></mm-icon>{item.label()}
						<mm-icon slot="end" name="chevron-right"></mm-icon>
					</mm-list-item>
				{/each}
			</mm-list>
		</mm-section>
	{/each}
</div>
