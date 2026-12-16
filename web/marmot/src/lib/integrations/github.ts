import { fetchApi } from '#lib/api.ts';

// Connect to GitHub: how pipelines connect without an access token, and the GitHub App behind it.

/** How this server connects pipelines to GitHub. `kind` is `app` for the instance's own App, `marmot` for Marmot's through Marmot Cloud. */
export interface GitHubStatus {
	available: boolean;
	kind: '' | 'app' | 'marmot';
	can_set_up: boolean;
}

/** The instance's own GitHub App, as Settings shows it. */
export interface GitHubApp {
	configured: boolean;
	app_id?: number;
	slug?: string;
	name?: string;
	owner?: string;
	html_url?: string;
	install_url?: string;
	/** Where an owner of the App changes its permissions on GitHub: choose Edit next to the App, then Permissions & events. */
	settings_url?: string;
	set_up_at?: string;
}

export interface ExistingGitHubApp {
	app_id: string;
	client_id: string;
	client_secret: string;
	private_key: string;
}

const UNAVAILABLE: GitHubStatus = { available: false, kind: '', can_set_up: false };

async function errorOf(res: Response, fallback: string): Promise<Error> {
	try {
		const data = await res.json();
		if (typeof data.error === 'string' && data.error) return new Error(data.error);
	} catch {
		// Not JSON: the fallback says enough
	}
	return new Error(fallback);
}

/** Whether pipelines can connect to GitHub; treated as unavailable when the server cannot say. */
export async function getGitHubStatus(): Promise<GitHubStatus> {
	try {
		const res = await fetchApi('/integrations/github');
		if (!res.ok) return UNAVAILABLE;
		return { ...UNAVAILABLE, ...((await res.json()) as Partial<GitHubStatus>) };
	} catch {
		return UNAVAILABLE;
	}
}

export async function getGitHubApp(fallback: string): Promise<GitHubApp> {
	const res = await fetchApi('/integrations/github/app');
	if (!res.ok) throw await errorOf(res, fallback);
	return (await res.json()) as GitHubApp;
}

export async function saveExistingGitHubApp(
	app: ExistingGitHubApp,
	fallback: string
): Promise<GitHubApp> {
	const res = await fetchApi('/integrations/github/app', {
		method: 'PUT',
		body: JSON.stringify(app)
	});
	if (!res.ok) throw await errorOf(res, fallback);
	return (await res.json()) as GitHubApp;
}

export async function removeGitHubApp(fallback: string): Promise<void> {
	const res = await fetchApi('/integrations/github/app', { method: 'DELETE' });
	if (!res.ok) throw await errorOf(res, fallback);
}

/** Sends the browser to GitHub to create an App from Marmot's manifest; GitHub brings it back to Settings. */
export async function createGitHubApp(organisation: string, fallback: string): Promise<void> {
	const res = await fetchApi('/integrations/github/app/manifest', {
		method: 'POST',
		body: JSON.stringify({ organisation: organisation.trim() })
	});
	if (!res.ok) throw await errorOf(res, fallback);
	const { url, manifest } = (await res.json()) as { url?: string; manifest?: string };
	if (typeof url !== 'string' || !url.startsWith('https://') || typeof manifest !== 'string') {
		throw new Error(fallback);
	}
	// GitHub only takes a manifest as a form post, so the browser leaves Marmot with one
	const form = document.createElement('form');
	form.method = 'post';
	form.action = url;
	const field = document.createElement('input');
	field.type = 'hidden';
	field.name = 'manifest';
	field.value = manifest;
	form.append(field);
	document.body.append(form);
	form.submit();
}
