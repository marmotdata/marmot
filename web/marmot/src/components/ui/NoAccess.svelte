<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';

	// What a page, a Settings section or a panel shows in place of its contents when the viewer may not see them, so a feature is never hidden only because of who is looking
	let {
		thing,
		compact = false,
		level
	}: {
		/** What the viewer cannot see, in lower case to sit mid-sentence, such as "tasks". */
		thing: string;
		/** The smaller form for a panel or a tile rather than a whole page. */
		compact?: boolean;
		/** Outline level of the heading, 1 where it stands in for the page title. */
		level?: number;
	} = $props();
</script>

<mm-empty-state
	heading={m.common_no_access_heading({ thing })}
	description={m.common_no_access_body()}
	{compact}
	{level}
	seed={5}
></mm-empty-state>
