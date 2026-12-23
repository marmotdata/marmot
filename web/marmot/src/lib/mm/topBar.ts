import { MmTopBar } from '@marmotdata/elements/classes/top-bar.js';
import { css } from 'lit';

/**
 * Works around @marmotdata/elements 0.1.18: the start and end of the top bar are always the same width, so in a window under about 1300px the end, which is the wider, runs back over the search and on a phone over the breadcrumbs too. Here the end keeps the room it needs, and the search gives way to the breadcrumbs in what is left. On a phone Ask Marmot is only its mark, still named by its text. Remove it once the element does this itself.
 */
MmTopBar.elementStyles.push(css`
	@container (max-width: 1319.98px) {
		.start {
			flex: 1 1 auto;
		}
		.end {
			flex: none;
		}
	}
	@container (min-width: 720px) and (max-width: 1319.98px) {
		.search {
			flex: 0 20 420px;
			min-width: 10rem;
		}
	}
	@container (max-width: 559.98px) {
		.assistant {
			gap: 0;
			padding-inline: var(--space-2);
			font-size: 0;
		}
	}
`);
