import { addressOf, inferProtocol, withScheme } from './form.ts';
import { permits } from './sensitive.ts';
import type {
	LocationSuggestion,
	ModelConnection,
	ModelLocation,
	ModelProtocol,
	PrivateData,
	SensitiveData
} from './api.ts';

// Who can run a model, and what each choice settles for the form that connects one.

/** Who runs a model: a provider by its id, own for one on hardware or a network of one's own, other for the rest, and empty until someone has said. */
export type Runner =
	| 'anthropic'
	| 'deepseek'
	| 'gemini'
	| 'groq'
	| 'mistral'
	| 'openai'
	| 'openrouter'
	| 'xai'
	| 'own'
	| 'other'
	| '';

export interface Provider {
	id: Runner;
	name: string;
	/** Where its API starts, by its own documentation. Empty for Anthropic, whose own address the server knows. */
	base_url: string;
	protocol: ModelProtocol;
}

/** The providers whose API Marmot speaks in full, by the alphabet. */
export const providers: Provider[] = [
	{ id: 'anthropic', name: 'Anthropic', base_url: '', protocol: 'anthropic' },
	{
		id: 'deepseek',
		name: 'DeepSeek',
		base_url: 'https://api.deepseek.com',
		protocol: 'openai'
	},
	{
		id: 'gemini',
		name: 'Google Gemini',
		base_url: 'https://generativelanguage.googleapis.com/v1beta/openai',
		protocol: 'openai'
	},
	{ id: 'groq', name: 'Groq', base_url: 'https://api.groq.com/openai/v1', protocol: 'openai' },
	{ id: 'mistral', name: 'Mistral', base_url: 'https://api.mistral.ai/v1', protocol: 'openai' },
	{ id: 'openai', name: 'OpenAI', base_url: 'https://api.openai.com/v1', protocol: 'openai' },
	{
		id: 'openrouter',
		name: 'OpenRouter',
		base_url: 'https://openrouter.ai/api/v1',
		protocol: 'openai'
	},
	{ id: 'xai', name: 'xAI', base_url: 'https://api.grok.com/v1', protocol: 'openai' }
];

export const providerOf = (runner: Runner): Provider | undefined =>
	providers.find((p) => p.id === runner);

/** The provider that gave out a key, when its form leaves no doubt. */
export function runnerOfKey(key: string): Runner {
	if (key.trim().startsWith('sk-ant-')) return 'anthropic';
	const address = addressOf(key);
	return (address && providers.find((p) => p.base_url === address)?.id) || '';
}

const hostOf = (address: string): string => {
	try {
		return new URL(address).host;
	} catch {
		return '';
	}
};

/** Who runs a model that is connected already, by its address. */
export function runnerOf(
	c: Pick<ModelConnection, 'protocol' | 'base_url' | 'location' | 'location_suggested'>
): Runner {
	if (!c.base_url) return c.protocol === 'anthropic' ? 'anthropic' : 'other';
	const known = providers.find(
		(p) =>
			p.protocol === c.protocol &&
			hostOf(p.base_url || 'https://api.anthropic.com') === hostOf(c.base_url)
	);
	if (known) return known.id;
	return c.location === 'local' || (!c.location && c.location_suggested === 'local')
		? 'own'
		: 'other';
}

/** What the form holds about the service. */
export interface Service {
	runner: Runner;
	/** The key chose the provider, so another key may choose again. */
	byKey: boolean;
	apiKey: string;
	baseURL: string;
	/** Empty to go by the address. */
	format: ModelProtocol | '';
	model: string;
}

export const noService: Service = {
	runner: '',
	byKey: false,
	apiKey: '',
	baseURL: '',
	format: '',
	model: ''
};

/** Chooses who runs the model. The key was given for whoever ran it before, so it stays only when that was nobody yet. */
export function chooseRunner(now: Service, runner: Runner): Service {
	if (runner === now.runner) return { ...now, byKey: false };
	const provider = providerOf(runner);
	return {
		...noService,
		runner,
		apiKey: now.runner ? '' : now.apiKey,
		baseURL: provider?.base_url ?? '',
		format: provider?.protocol ?? ''
	};
}

/** Takes a key as it is typed. One whose form is certain chooses its provider, unless a person has chosen. */
export function typeKey(now: Service, apiKey: string): Service {
	const runner = runnerOfKey(apiKey);
	if ((now.runner && !now.byKey) || runner === now.runner) return { ...now, apiKey };
	return { ...chooseRunner(now, runner), apiKey, byKey: !!runner };
}

/** Which API the service speaks. */
export const protocolOf = (s: Service): ModelProtocol => s.format || inferProtocol(s.baseURL);

/** Where the form's key may be sent, or nothing until a person or the key itself has said. Only Anthropic can go without an address. */
export function addressFor(s: Service): { protocol: ModelProtocol; base_url: string } | undefined {
	const [protocol, base_url] = [protocolOf(s), withScheme(s.baseURL)];
	if (!s.runner) return;
	if (!base_url && (s.runner !== 'anthropic' || protocol !== 'anthropic')) return;
	return { protocol, base_url };
}

/** The server a service answers at, which a key is given for. */
export const originOf = (s: Service): string =>
	hostOf(
		withScheme(s.baseURL) || (protocolOf(s) === 'anthropic' ? 'https://api.anthropic.com' : '')
	);

/** Where a model runs, from who was said to run it. Its address and name can only make that less near: undefined while they are being looked at, and external when nobody can tell. */
export function runsAt(
	runner: Runner,
	suggestion: LocationSuggestion | null | undefined
): ModelLocation | '' {
	if (!runner) return '';
	if (runner !== 'own') return 'external';
	if (suggestion === undefined) return '';
	return suggestion?.location_suggested === 'local' ? 'local' : 'external';
}

/** Whether the rule for the whole instance keeps private data from a model that runs there, whatever is chosen for the model. */
export const ruleWithholds = (
	allowed: SensitiveData['allowed'] | undefined,
	location: ModelLocation | ''
): boolean =>
	!!allowed && !permits(allowed, { location: location || undefined, private_data: 'allowed' });

/** Whether the rule for the whole instance goes by where a model runs and by nothing else. */
export const strictOn = (allowed: SensitiveData['allowed'] | undefined): boolean =>
	allowed === 'local' || allowed === 'local_private';

/** What to save about private data, or nothing where the connection as saved would do what the box says already. So one that nobody chose for keeps going by its location. */
export function privateDataOf(box: {
	withhold: boolean;
	/** Someone pressed it. */
	touched: boolean;
	editing: ModelConnection | null;
	/** The address or protocol is another, for which the server drops what was allowed. */
	moved: boolean;
	allowed: SensitiveData['allowed'] | undefined;
	location: ModelLocation | '';
}): PrivateData | undefined {
	const { withhold, editing, moved } = box;
	if (editing && !box.touched) {
		const private_data =
			moved && editing.private_data === 'allowed' ? undefined : editing.private_data;
		const may = permits(box.allowed ?? 'per_model', {
			location: box.location || undefined,
			private_data
		});
		if (may === !withhold) return;
	}
	return withhold ? 'withheld' : 'allowed';
}
