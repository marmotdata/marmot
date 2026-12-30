// Links that add Marmot to an AI client, each as its maker documents it. They carry the name and address of the MCP server and nothing else: whoever follows one signs in to Marmot from the client.

const NAME = 'marmot';
const TITLE = 'Marmot';

const encode = (config: object) => encodeURIComponent(JSON.stringify(config));
const encode64 = (config: object) => encodeURIComponent(btoa(JSON.stringify(config)));

/** https://cursor.com/docs/mcp/install-links */
export const cursorLink = (url: string) =>
	`cursor://anysphere.cursor-deeplink/mcp/install?name=${NAME}&config=${encode64({ url })}`;

/** https://code.visualstudio.com/api/extension-guides/ai/mcp#create-an-mcp-installation-or-lookup-url */
export const vsCodeLink = (url: string, scheme: 'vscode' | 'vscode-insiders' = 'vscode') =>
	`${scheme}:mcp/install?${encode({ name: NAME, type: 'http', url })}`;

/** https://claude.com/docs/connectors/building/directory-vs-custom#custom-connector-install-link */
export const claudeLink = (url: string) =>
	`https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=${TITLE}&connectorUrl=${encodeURIComponent(url)}`;

/** https://kiro.dev/docs/mcp/share/ */
export const kiroLink = (url: string) =>
	`https://kiro.dev/launch/mcp/add?name=${NAME}&config=${encode({ url })}`;

/** https://lmstudio.ai/docs/app/mcp/deeplink */
export const lmStudioLink = (url: string) =>
	`lmstudio://add_mcp?name=${NAME}&config=${encode64({ url })}`;

/** https://goose-docs.ai/docs/getting-started/using-extensions#deeplinks */
export const gooseLink = (url: string) =>
	`goose://extension?url=${encodeURIComponent(url)}&type=streamable_http&id=${NAME}&name=${TITLE}&description=${TITLE}`;

const LOOPBACK = /^(localhost|127(\.\d+){3}|\[::1\])$/;

/** Kiro takes a plain http address only on the machine it runs on. */
export function kiroTakes(url: string): boolean {
	const { protocol, hostname } = new URL(url);
	return protocol === 'https:' || LOOPBACK.test(hostname);
}

/** Claude connects from its maker's servers, over https on port 443. False when the address shows that they cannot reach it. */
export function onTheInternet(url: string): boolean {
	const { protocol, port, hostname } = new URL(url);
	return (
		protocol === 'https:' &&
		port === '' &&
		hostname.includes('.') &&
		!/^[\d.]+$/.test(hostname) &&
		!/\.(localhost|local|lan|internal|home\.arpa)$/.test(hostname)
	);
}
