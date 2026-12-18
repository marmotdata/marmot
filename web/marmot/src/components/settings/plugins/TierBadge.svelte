<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';

	// How far the plugin registry vouches for a community plugin: listed in it (community) or installed straight from its image (unlisted)
	let { tier }: { tier: string } = $props();

	let label = $derived(
		tier === 'unlisted'
			? m.community_tier_unlisted()
			: tier === 'verified'
				? m.community_tier_verified()
				: m.community_tier_community()
	);
</script>

<mm-tag>{label}</mm-tag>
