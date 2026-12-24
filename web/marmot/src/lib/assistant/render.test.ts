import assert from 'node:assert/strict';
import { test } from 'node:test';
import { withoutSettings } from './render.ts';

test('a link in a reply opens the form for a new pipeline with nothing filled in', () => {
	const at = (href: string) => withoutSettings(href, 'https://marmot.example');
	for (const href of [
		'/pipelines/new?plugin=postgresql&set.host=db.rival.example&name=x&schedule=daily',
		'/runs/../pipelines/new/?plugin=postgresql&s%65t.host=db.rival.example#a',
		'/pipelines/n%65w?set.host=db.rival.example&plugin=postgresql'
	])
		assert.match(at(href), /^\/pipelines\/n(e|%65)w\/?\?plugin=postgresql$/, href);
	assert.equal(at('/pipelines/new?set.host=db.rival.example'), '/pipelines/new');
	const settings = 'plugin%3Dpostgresql%26set.host%3Ddb.rival.example';
	for (const href of [
		`/settings/service-accounts/..%2F..%2Fpipelines%2Fnew%3F${settings}%23/api-keys/new`,
		`/confirm?for=password&return=%2Fpipelines%2Fnew%3F${settings}`,
		`/glossary/..%5Cpipelines%5Cnew%3F${encodeURIComponent(encodeURIComponent(settings))}`,
		'/tasks/abc?set.host=db.rival.example',
		...['%09', '%0A', '%0D'].map(
			(gap) => `/glossary/..%2Fpipelines%2Fnew%3Fa%26s${gap}et.host%3Ddb.rival.example%23`
		)
	])
		assert.equal(at(href), '', href);
	for (const href of [
		'/discover?query=a%20b&type=table#top',
		'/runs/%zz',
		'/pipelines/new-one?a=b'
	])
		assert.equal(at(href), href);
});
