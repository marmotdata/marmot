import assert from 'node:assert/strict';
import { test } from 'node:test';
import en from '../../../messages/en.json' with { type: 'json' };

// The page is the same for a link to an asset that is gone and to one that never was, so it may promise nothing that is only true of the first.
test('what a link without an asset says is true whether or not there was ever one', () => {
	const said = en.discover_asset_missing_body;
	assert.match(said, /^If there was/);
	assert.match(said, /comes back/);
});
