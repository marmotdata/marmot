import assert from 'node:assert/strict';
import { test } from 'node:test';
import { markdownToHtml } from './markdown.ts';

test('keeps single line breaks on the first render', () => {
	assert.equal(markdownToHtml('one\ntwo'), '<p>one<br>two</p>\n');
});

test('shows placeholders as typed when raw HTML is off', () => {
	assert.equal(
		markdownToHtml('s3://landing/<country>/customers.csv', { rawHtml: false }),
		'<p>s3://landing/&lt;country&gt;/customers.csv</p>\n'
	);
	assert.equal(
		markdownToHtml('<div>\nblock\n</div>', { rawHtml: false }),
		'&lt;div&gt;\nblock\n&lt;/div&gt;'
	);
});

test('still renders markdown when raw HTML is off', () => {
	assert.equal(
		markdownToHtml('**paid** in `orders`', { rawHtml: false }),
		'<p><strong>paid</strong> in <code>orders</code></p>\n'
	);
});
