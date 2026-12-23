import type {
	DefaultPrices,
	LocationSuggestion,
	ModelConnection,
	ModelConnectionInput,
	ModelLocation,
	ModelProtocol
} from './api.ts';

/** Which API a model speaks, from what someone typed: Anthropic's own, or the one nearly everything else offers. The form has a way to say otherwise. */
export function inferProtocol(baseURL: string, model: string, key = ''): ModelProtocol {
	const address = baseURL.trim().toLowerCase();
	if (address) return /(^|[/.])anthropic\.com(?=[:/]|$)/.test(address) ? 'anthropic' : 'openai';
	// A gateway's key is not Anthropic's to see because the model behind it is Claude
	if (key.trim()) return key.trim().startsWith('sk-ant-') ? 'anthropic' : 'openai';
	return /^claude/i.test(model.trim()) ? 'anthropic' : 'openai';
}

/** Where a key belongs, when its form leaves no doubt. OpenAI's hold its name in base64, which its documentation does not say and secret scanners go by, and OpenRouter documents its form. Many services give out keys that only start with sk-, so those get no address, since a guess would hand one to a stranger. */
export function addressOf(key: string): string {
	if (/^sk-(proj|svcacct)-[\w-]+T3BlbkFJ[\w-]+$/.test(key.trim()))
		return 'https://api.openai.com/v1';
	if (/^sk-or-v1-[\da-f]{64}$/.test(key.trim())) return 'https://openrouter.ai/api/v1';
	return '';
}

/** An address with the scheme people leave out: plain HTTP only for this machine or a private network, so a key never crosses the internet in the open. */
export function withScheme(typed: string): string {
	const address = typed.trim();
	if (!address || /^[a-z][a-z\d+.-]*:\/\//i.test(address)) return address;
	const near =
		/^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|host\.docker\.internal|\[::1\])/i;
	return (near.test(address) ? 'http://' : 'https://') + address;
}

/** Whether an address someone typed names localhost, which in a container is the container itself. */
export const onLocalhost = (typed: string): boolean =>
	/^(https?:\/\/)?(localhost|127\.0\.0\.1|\[::1\])(?=[:/]|$)/i.test(typed.trim());

/** Whether an address someone typed means the machine Marmot runs on, by one of its usual names. */
export const onThisMachine = (typed: string): boolean =>
	/^(https?:\/\/)?(localhost|127\.0\.0\.1|\[::1\]|host\.docker\.internal)(?=[:/]|$)/i.test(
		typed.trim()
	);

/** The context window to start with for a model whose service names one. A long conversation is sent whole each time, so a huge window would also be a huge bill. */
export const startingContext = (offered: number | undefined) =>
	offered ? Math.min(offered, 200_000) : 0;

/** A model's name for people. llama.cpp calls a model by the name of its file. */
export const shownName = (model: string) => model.trim().replace(/\.gguf$/i, '');

/** A name for a model nobody named: its own, with a number when that is taken. */
export function nameFor(model: string, taken: string[]): string {
	const base = model.trim();
	const used = new Set(taken.map((n) => n.toLowerCase()));
	let name = base;
	for (let n = 2; used.has(name.toLowerCase()); n++) name = `${base} ${n}`;
	return name;
}

/** A connection as a save takes it. A save replaces everything but the key, so a change to one part sends the rest as it was. */
export const inputOf = (c: ModelConnection): ModelConnectionInput => ({
	name: c.name,
	protocol: c.protocol,
	base_url: c.base_url,
	model: c.model,
	context_tokens: c.context_tokens,
	max_output_tokens: c.max_output_tokens,
	effort: c.effort,
	input_price_per_mtok: c.input_price_per_mtok,
	output_price_per_mtok: c.output_price_per_mtok,
	cached_input_price_per_mtok: c.cached_input_price_per_mtok,
	location: c.location
});

/** What a model costs if its price is left empty, undefined when Marmot does not know. A local model costs nothing, unless its name says that it is a hosted one behind a local address. */
export function defaultPrices(
	location: ModelLocation | '' | undefined,
	suggestion: LocationSuggestion | null
): DefaultPrices | undefined {
	if (suggestion?.default_prices) return suggestion.default_prices;
	if (location !== 'local' || suggestion?.location_suggested !== 'local') return undefined;
	return { input_price_per_mtok: 0, output_price_per_mtok: 0, source: 'local' };
}

/** The prices a connection is counted by: what somebody entered, and only that, or else the ones Marmot knows. */
export function pricesOf(c: ModelConnection) {
	const own = [c.input_price_per_mtok, c.output_price_per_mtok, c.cached_input_price_per_mtok];
	const from = own.some((p) => p != null) ? c : c.default_prices;
	return {
		input: from?.input_price_per_mtok,
		output: from?.output_price_per_mtok,
		cached: from?.cached_input_price_per_mtok
	};
}
