import { css } from 'lit';
import { MmSchemaTable } from '@marmotdata/elements/classes/schema-table.js';
import type { MmSwitch } from '@marmotdata/elements/classes/switch.js';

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
			.panel [hidden] {
				display: none;
			}
			.fixed {
				color: var(--mm-text-2);
			}
			.marker::part(description) {
				padding-inline-start: 0;
			}
			.panel {
				scroll-margin-block-start: var(--space-12);
			}
			:host([density='compact']) .row .known {
				grid-row: 1;
				grid-column: 3;
				overflow: hidden;
				text-overflow: ellipsis;
				white-space: nowrap;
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
	#fixed = '';
	#unsure = '';
	#saving = false;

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

	/** Why the open field counts as personal data whatever is switched, or nothing when that is up to people. */
	get fixed(): string {
		return this.#fixed;
	}
	set fixed(why: string) {
		this.#fixed = why;
		this.requestUpdate();
	}

	/** Whether a mark of personal data is being saved. The outline knows that as well, but does not set its switch again after this has. */
	get saving(): boolean {
		return this.#saving;
	}
	set saving(is: boolean) {
		this.#saving = is;
		this.requestUpdate();
	}

	/** Why Marmot can't tell whether the open field is personal data, or nothing when it can. A switch that is off then says so, and a reader is told nothing. */
	get unsure(): string {
		return this.#unsure;
	}
	set unsure(why: string) {
		this.#unsure = why;
		this.requestUpdate();
	}

	#fixPersonal(panel: Element): void {
		const control = panel.querySelector<MmSwitch>('mm-switch.marker');
		if (control) {
			control.disabled = !!this.#fixed || this.#saving;
			control.description = this.#fixed || (control.checked ? '' : this.#unsure);
		}
		const list = panel.querySelector('dl');
		// Certified stands after it, for a reader only where the field is
		const last = control || list?.querySelector('mm-tag[variant="certified"]') ? -2 : -1;
		const label = [...(list?.querySelectorAll('dt') ?? [])].at(last);
		const marked = !!list?.querySelector('mm-tag[variant="pii"]');
		for (const part of [label, label?.nextElementSibling])
			part?.toggleAttribute('hidden', !!this.#unsure && !control && !marked);
		// Whoever may not edit has a tag in the place of the switch
		const place = control
			? undefined
			: panel.querySelector('dl mm-tag[variant="pii"]')?.closest('dd');
		const said = panel.querySelector('.fixed');
		if (!place || !this.#fixed) return said?.remove();
		const note = said ?? document.createElement('div');
		note.className = 'fixed';
		note.textContent = this.#fixed;
		if (note.parentElement !== place) place.append(note);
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
		this.#fixPersonal(panel);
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
