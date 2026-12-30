import {
	AS_SAVED,
	OTHER,
	anySet,
	applies,
	canUse,
	firstWay,
	foldsOthers,
	missingFor,
	offeredWays,
	switchTo,
	wayInUse,
	waysToSignIn,
	type SignInMethod
} from '#lib/integrations/signIn.ts';
import type { ConfigField, ConfigObject, ConfigValue } from './pipeline.ts';

interface Form {
	/** The ways the plugin declares. */
	declared: SignInMethod[];
	/** The identities the server can sign in with. */
	held: string[];
	spec: ConfigField[];
	config: ConfigObject;
	/** The settings of a pipeline that exists already, as they were saved. */
	saved?: ConfigObject;
	/** The way chosen. It is the form's, so that it outlives a visit to another step. */
	chosen: string;
	choose: (id: string) => void;
	onedit: (path: string) => void;
}

/** How a source signs in, as its form has it: the ways to offer, the one chosen and the settings that go with it. */
export class SignInChoice {
	readonly #form: () => Form;
	readonly #ways = $derived.by(() => {
		const { declared, spec } = this.#form();
		return waysToSignIn(declared, spec);
	});
	// Fills in again what was typed for a way when somebody comes back to it
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- nothing shown reads it
	readonly #aside = new Map<string, ConfigValue>();
	#switched = $state(false);

	/** The ways to choose from; none when there is nothing to choose, and the form then shows every setting. */
	readonly offered: SignInMethod[] = $derived.by(() => {
		const { spec, config, held, chosen } = this.#form();
		const offered = offeredWays(this.#ways, spec, config, held, chosen);
		return offered.length > 1 ? offered : [];
	});
	readonly current = $derived(this.offered.find((method) => method.id === this.#form().chosen));

	/** Whether the settings people know stand where they always do, with the other ways folded below them. */
	readonly folds: boolean = $derived(foldsOthers(this.offered));

	/** To be made as the form's settings appear, as it settles the way they start with. */
	constructor(form: () => Form) {
		this.#form = form;
		$effect.pre(() => {
			if (!this.current) this.#settle();
		});
	}

	#settle() {
		const { spec, config, held, saved, chosen, choose, onedit } = this.#form();
		if (this.#ways.all.length === 0) return;
		if (this.#ways.all.some((method) => method.id === chosen)) {
			// Another setting left no room for the way chosen, so Marmot's identity must not be asked for any more
			this.#switched = true;
			if (config.audience) {
				delete config.audience;
				onedit('audience');
			}
			choose('');
			return;
		}
		const usable = this.#ways.all.filter((method) => applies(method, spec, saved ?? config));
		if (saved && !this.#switched) {
			const used = wayInUse(usable, spec, saved, held, true);
			const offered = offeredWays(this.#ways, spec, config, held, used?.id);
			if (offered.length < 2) return;
			choose(offered.some((method) => method.id === used?.id) ? (used?.id ?? '') : AS_SAVED);
			return;
		}
		if (this.offered.length === 0) return;
		const start = wayInUse(this.offered, spec, config, held, false) ?? firstWay(this.offered);
		if (!start) return;
		const changed = switchTo(start, this.#ways, config, this.#aside);
		choose(start.id);
		if (this.#switched) changed.forEach(onedit);
	}

	/** Switches to another way. */
	pick(id: string) {
		const { config, choose, onedit } = this.#form();
		const method = this.offered.find((way) => way.id === id);
		if (!method || method === this.current) return;
		this.#switched = true;
		const changed = switchTo(method, this.#ways, config, this.#aside);
		choose(id);
		changed.forEach(onedit);
	}

	/** Whether the server lacks the identity the source signs in with. */
	get unable(): boolean {
		return !!this.current && !canUse(this.current, this.#form().held);
	}

	/** Whether a saved source has no setting to sign in with. */
	get unset(): boolean {
		const { spec, saved } = this.#form();
		return !!saved && !anySet(this.#ways, spec, saved);
	}

	/** Whether a setting belongs to a way other than the one chosen. */
	hides(path: string): boolean {
		const { current } = this;
		if (!current || current.id === AS_SAVED) return false;
		return this.#ways.settings.includes(path) && !current.fields?.includes(path);
	}

	requires(path: string): boolean {
		return this.current?.required?.includes(path) ?? false;
	}

	/** Whether the settings of the way chosen stand under the choice, and not where the plugin has them. */
	get holds(): boolean {
		return !!this.current && !(this.folds && this.current === this.offered[0]);
	}

	/** Whether a setting of the plugin holds what some way signs in with, and so stands under the choice. */
	places(name: string): boolean {
		const has = (path: string) => path.split('.')[0] === name;
		if (!this.current || !this.#ways.settings.some(has)) return false;
		return this.holds || !this.current.fields?.some(has);
	}

	/** Whether the credentials the server found for itself can be used. */
	get other(): boolean {
		return !this.current || this.current.id === OTHER || this.current.id === AS_SAVED;
	}

	/** The setting still to be filled in for the way chosen. A saved source worked without it until somebody chose another way. */
	get missing(): string {
		const { config, saved } = this.#form();
		if (!this.current || (saved && !this.#switched)) return '';
		return missingFor(this.current, config) ?? '';
	}
}
