import type { ConfigObject, ConnectionTestResult } from './pipeline.ts';

interface Settings {
	/** What the source is reached with. */
	connection: string;
	/** What is left out of it, which the numbers found depend on. */
	filter: string;
}

interface Question {
	settings: Settings;
	/** Ends once the settings are no longer those asked about. */
	signal: AbortSignal;
}

/** What a connection test said. It belongs to the settings it was asked for, so it is there only while the form holds exactly those. */
export class ConnectionAnswer {
	/** The settings as they are now. */
	#now: Settings;
	#given = $state.raw<{
		settings: Settings;
		result: ConnectionTestResult | null;
		error: string;
	} | null>(null);
	#running = $state.raw<{ question: Question; stop: AbortController } | null>(null);
	#seen = [] as string[];

	/** To be made as a component starts, as it watches the settings from then on. */
	constructor(pluginId: () => string, config: () => ConfigObject) {
		// Each a value of its own, so that a change of tags or filters does not pass for a new answer
		const connection = $derived.by(() => {
			const { filter: _filter, tags: _tags, external_links: _links, ...rest } = config();
			return JSON.stringify([pluginId(), rest]);
		});
		const filter = $derived(JSON.stringify(config().filter ?? null));
		this.#now = {
			get connection() {
				return connection;
			},
			get filter() {
				return filter;
			}
		};
		$effect(() => {
			if (!this.#running || this.belongs(this.#running.question)) return;
			// What was kept on the page until this test answers has nothing to wait for any more
			this.#given = null;
			this.#running.stop.abort();
		});
	}

	get result(): ConnectionTestResult | null {
		const given = this.#given;
		if (!given || given.settings.connection !== this.#now.connection) return null;
		return given.result;
	}

	/** Whether the numbers found still hold, which depend on the filters as well. */
	get counts(): boolean {
		return this.#given?.settings.filter === this.#now.filter;
	}

	get error(): string {
		return this.#given?.settings.connection === this.#now.connection ? this.#given.error : '';
	}

	get running(): boolean {
		return this.#running !== null;
	}

	/** Whether what a source says to these settings is shown or was nothing to show, so that creating a pipeline does not wait again. */
	get seen(): boolean {
		const { connection } = this.#now;
		return this.#given?.settings.connection === connection || this.#seen.includes(connection);
	}

	/** Starts a question about the settings as they are now. */
	ask(): Question {
		const stop = new AbortController();
		const question = { settings: { ...this.#now }, signal: stop.signal };
		this.#running = { question, stop };
		return question;
	}

	/** Whether the form still holds what was asked about. */
	belongs(question: Question): boolean {
		return !question.signal.aborted && question.settings.connection === this.#now.connection;
	}

	give(question: Question, result: ConnectionTestResult | null, error = '') {
		this.#given = { settings: question.settings, result, error };
	}

	end(question: Question) {
		if (this.#running?.question === question) this.#running = null;
	}

	/** Notes that a source was asked and brought nothing to show. */
	see(question: Question) {
		this.#seen.push(question.settings.connection);
	}

	clear() {
		this.#given = null;
	}

	/** What is shown now, to be kept across a change that a button in it makes. */
	get shown() {
		return this.result || this.error ? this.#given : null;
	}

	/** Goes on showing it for the settings as they are after that change. */
	keep(shown = this.#given) {
		if (shown) this.#given = { ...shown, settings: { ...this.#now } };
	}
}
