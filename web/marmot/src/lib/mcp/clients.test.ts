import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
	claudeLink,
	cursorLink,
	gooseLink,
	kiroLink,
	kiroTakes,
	lmStudioLink,
	onTheInternet,
	vsCodeLink
} from './clients.ts';

const port = 'http://localhost:8080/api/v1/mcp';
const prefix = 'https://data.example.com/marmot/api/v1/mcp';

// The encoded settings were made with `printf '{"url":"…"}' | base64 -w0`, as the makers describe, not with the code under test
const port64 = 'eyJ1cmwiOiJodHRwOi8vbG9jYWxob3N0OjgwODAvYXBpL3YxL21jcCJ9';
const prefix64 = 'eyJ1cmwiOiJodHRwczovL2RhdGEuZXhhbXBsZS5jb20vbWFybW90L2FwaS92MS9tY3AifQ%3D%3D';

test('Cursor', () => {
	const start = 'cursor://anysphere.cursor-deeplink/mcp/install?name=marmot&config=';
	assert.equal(cursorLink(port), start + port64);
	assert.equal(cursorLink(prefix), start + prefix64);
});

test('VS Code and its Insiders build', () => {
	const portConfig =
		'%7B%22name%22%3A%22marmot%22%2C%22type%22%3A%22http%22%2C%22url%22%3A%22http%3A%2F%2Flocalhost%3A8080%2Fapi%2Fv1%2Fmcp%22%7D';
	const prefixConfig =
		'%7B%22name%22%3A%22marmot%22%2C%22type%22%3A%22http%22%2C%22url%22%3A%22https%3A%2F%2Fdata.example.com%2Fmarmot%2Fapi%2Fv1%2Fmcp%22%7D';
	assert.equal(vsCodeLink(port), `vscode:mcp/install?${portConfig}`);
	assert.equal(vsCodeLink(prefix), `vscode:mcp/install?${prefixConfig}`);
	assert.equal(
		vsCodeLink(prefix, 'vscode-insiders'),
		`vscode-insiders:mcp/install?${prefixConfig}`
	);
});

test('Claude', () => {
	const start =
		'https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=Marmot&connectorUrl=';
	assert.equal(
		claudeLink(prefix),
		`${start}https%3A%2F%2Fdata.example.com%2Fmarmot%2Fapi%2Fv1%2Fmcp`
	);
	assert.equal(
		claudeLink('https://data.example.com:8443/api/v1/mcp'),
		`${start}https%3A%2F%2Fdata.example.com%3A8443%2Fapi%2Fv1%2Fmcp`
	);
});

test('Kiro', () => {
	const start = 'https://kiro.dev/launch/mcp/add?name=marmot&config=';
	assert.equal(
		kiroLink(port),
		`${start}%7B%22url%22%3A%22http%3A%2F%2Flocalhost%3A8080%2Fapi%2Fv1%2Fmcp%22%7D`
	);
	assert.equal(
		kiroLink(prefix),
		`${start}%7B%22url%22%3A%22https%3A%2F%2Fdata.example.com%2Fmarmot%2Fapi%2Fv1%2Fmcp%22%7D`
	);
});

test('LM Studio', () => {
	assert.equal(lmStudioLink(port), `lmstudio://add_mcp?name=marmot&config=${port64}`);
	assert.equal(lmStudioLink(prefix), `lmstudio://add_mcp?name=marmot&config=${prefix64}`);
});

test('goose', () => {
	const end = '&type=streamable_http&id=marmot&name=Marmot&description=Marmot';
	assert.equal(
		gooseLink(port),
		`goose://extension?url=http%3A%2F%2Flocalhost%3A8080%2Fapi%2Fv1%2Fmcp${end}`
	);
	assert.equal(
		gooseLink(prefix),
		`goose://extension?url=https%3A%2F%2Fdata.example.com%2Fmarmot%2Fapi%2Fv1%2Fmcp${end}`
	);
});

test('Claude is offered only an address its servers may reach', () => {
	assert.ok(onTheInternet(prefix));
	assert.ok(onTheInternet('https://marmot.example.com:443/api/v1/mcp'));
	for (const url of [
		port,
		'http://marmot.example.com/api/v1/mcp',
		'https://marmot.example.com:8443/api/v1/mcp',
		'https://marmot/api/v1/mcp',
		'https://nas.local/api/v1/mcp',
		'https://192.168.1.20/api/v1/mcp',
		'https://[::1]/api/v1/mcp'
	])
		assert.ok(!onTheInternet(url), url);
});

test('Kiro is offered plain http only on this machine', () => {
	for (const url of [prefix, port, 'http://127.0.0.1:8080/x', 'http://[::1]:8080/x'])
		assert.ok(kiroTakes(url), url);
	for (const url of [
		'http://nas:8080/x',
		'http://127.example.com/x',
		'http://localhost.example.com/x'
	])
		assert.ok(!kiroTakes(url), url);
});
