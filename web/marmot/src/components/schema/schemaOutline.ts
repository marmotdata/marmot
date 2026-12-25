import { css } from 'lit';
import { MmSchemaTable } from '@marmotdata/elements/classes/schema-table.js';

/**
 * The design system's schema outline with room for what is known of a field: a slot `row:<path>` under a field's name for each path in `known`, and a slot `field` in the open field's panel, which is there only while it is filled.
 */
export class SchemaOutline extends MmSchemaTable {
	static styles = [
		...MmSchemaTable.styles,
		css`
			.row .known {
				grid-row: 2;
				grid-column: 2 / 4;
				min-width: 0;
			}
			.row:has(.known) .line2 {
				grid-row: 3;
			}
			/* A click on the text is one on the row, which opens the field */
			.row .known ::slotted(*) {
				pointer-events: none;
			}
			/* A field without a description says nothing of it, the panel offers to write one */
			.row .desc.none {
				display: none;
			}
			.row .line2:not(:has(> :not(.desc.none))) {
				display: none;
			}
			.panel section[hidden] {
				display: none;
			}
			.panel {
				scroll-margin-block-start: var(--space-12);
			}
			:host([density='compact']) .row .known {
				grid-row: 1;
				grid-column: 3;
				/* One line, where whatever has no room wraps out of sight */
				max-block-size: 1lh;
				overflow: hidden;
			}
			:host([density='compact']) .row:has(.known) .line2 {
				grid-row: 1;
			}
			:host([density='compact']) .row:has(.desc:not(.none)) .known:not(.kept),
			:host([density='compact']) .row:has(.known.kept) .desc {
				display: none;
			}
		`
	];

	#known: ReadonlySet<string> = new Set();
	#kept: ReadonlySet<string> = new Set();

	/** The paths of the fields that something is known of. */
	get known(): ReadonlySet<string> {
		return this.#known;
	}
	set known(paths: ReadonlySet<string>) {
		this.#known = paths;
		this.requestUpdate();
	}

	/** Those of them that people kept words about, which go before a description where there is room for one of the two. */
	get kept(): ReadonlySet<string> {
		return this.#kept;
	}
	set kept(paths: ReadonlySet<string>) {
		this.#kept = paths;
		this.requestUpdate();
	}

	protected override updated(changed?: Map<PropertyKey, unknown>): void {
		super.updated();
		// Lit keeps to the nodes between its own markers, so one after them stays where it is put. It uses rows again for other fields, so each is looked at.
		for (const row of this.renderRoot.querySelectorAll<HTMLElement>('.row')) {
			const path = row.dataset.key ?? '';
			let cell = row.querySelector<HTMLElement>('.known');
			if (!this.#known.has(path)) {
				cell?.remove();
				continue;
			}
			if (!cell) {
				cell = document.createElement('span');
				cell.className = 'known';
				cell.setAttribute('role', 'gridcell');
				cell.append(document.createElement('slot'));
				row.append(cell);
			}
			cell.classList.toggle('kept', this.#kept.has(path));
			const slot = cell.firstElementChild as HTMLSlotElement;
			if (slot.name !== `row:${path}`) slot.name = `row:${path}`;
		}
		const panel = this.renderRoot.querySelector('.panel');
		if (!panel) return;
		if (!panel.querySelector('.known')) {
			// After the description, which stays as near as it is without this
			const section = document.createElement('section');
			section.className = 'known';
			const slot = document.createElement('slot');
			slot.name = 'field';
			const show = () => (section.hidden = slot.assignedElements().length === 0);
			slot.addEventListener('slotchange', show);
			section.append(slot);
			panel.querySelectorAll('section')[1]?.after(section);
			show();
		}
		// Where there is no room beside the outline the panel stands under it, out of sight in a long one
		if (
			changed?.has('selected') &&
			this.selected &&
			panel.getBoundingClientRect().top >=
				(panel.previousElementSibling?.getBoundingClientRect().bottom ?? Infinity)
		) {
			panel.scrollIntoView({ block: 'start' });
		}
	}
}

if (!customElements.get('marmot-schema-outline')) {
	customElements.define('marmot-schema-outline', SchemaOutline);
}
