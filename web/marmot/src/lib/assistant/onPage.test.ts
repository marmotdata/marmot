import assert from 'node:assert/strict';
import { test } from 'node:test';
import { onPage, setPageShows } from './onPage.ts';

const open = (id: string, path: string, params: Record<string, string> = {}) => ({
	route: { id },
	params,
	url: new URL(path, 'https://marmot.example.com')
});
const change = (path: string, body?: unknown) => ({ path: `/api/v1${path}`, body });

const home = open('/', '/');
const asset = open('/discover/[type]/[service]/[name]', '/discover/table/postgresql/orders', {
	type: 'table',
	service: 'postgresql',
	name: 'orders'
});

test('a change shows on the page of the asset it was made to and on no other', () => {
	const tag = change('/assets/tags/a1', { tag: 'gold' });
	setPageShows('/discover/table/postgresql/orders', ['a1', 'mrn://asset/table/postgresql/orders']);
	assert.equal(onPage(tag, asset), true);
	assert.equal(onPage(change('/assets/tags/a2', { tag: 'orders' }), asset), false);
	assert.equal(onPage(change('/assets/owners/', { asset_id: 'a1' }), asset), true);
	assert.equal(onPage(change('/products/assets/p1', { asset_ids: ['a1'] }), asset), true);
	const edge = { source: 'mrn://asset/table/postgresql/orders', target: 'mrn://asset/x/y/z' };
	assert.equal(onPage(change('/lineage/direct', edge), asset), true);
	assert.equal(onPage(tag, home), false);
	assert.equal(onPage(tag, open('/runs', '/runs')), false);
	// The page of another asset that has not said yet what it shows
	assert.equal(onPage(tag, { ...asset, url: new URL('https://x.test/discover/a/b/c') }), false);
});

test('a list shows changes to what it lists', () => {
	assert.equal(onPage(change('/assets/a1'), open('/discover', '/discover')), true);
	assert.equal(onPage(change('/teams', {}), open('/settings/teams', '/settings/teams')), true);
	assert.equal(onPage(change('/teams', {}), open('/settings', '/settings')), false);
	assert.equal(onPage(change('/products/'), open('/products', '/products')), true);
	assert.equal(onPage(change('/query/saved'), open('/query', '/query')), true);
	assert.equal(onPage(change('/query/saved'), open('/query-audit', '/query-audit')), false);
	const term = open('/glossary/[[id]]', '/glossary/t1', { id: 't1' });
	assert.equal(onPage(change('/glossary/t2'), term), true);
});

test('the page of one thing shows changes to it alone', () => {
	const product = open('/products/[id]', '/products/p1', { id: 'p1' });
	assert.equal(onPage(change('/products/p1'), product), true);
	assert.equal(onPage(change('/products/assets/p1/a7'), product), true);
	assert.equal(onPage(change('/products/p2'), product), false);
	assert.equal(onPage(change('/docs/entity/data_product/p1/pages'), product), true);
	assert.equal(onPage(change('/docs/pages/d1'), product), true);
	assert.equal(onPage(change('/docs/pages/d1'), home), false);
});
