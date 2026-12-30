import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import { permissionMatrix } from './summary.ts';
import type { Permission } from './types.ts';

// Every permission a migration adds is a row and a column of the grid, so one without a label would show its raw name.
const dir = new URL('../../../../../internal/store/postgres/migrations/', import.meta.url);
const ROW = /\(\s*'([a-z_]+)',\s*'((?:[^']|'')*)',\s*'([a-z_]+)',\s*'([a-z_]+)'\s*\)/g;

const ups = readdirSync(dir).map((file) => ({
	file,
	up: readFileSync(new URL(file, dir), 'utf8').split('---- create above / drop below ----')[0]
}));

// A permission a later migration takes away is on no instance
const removed = new Set(
	ups.flatMap(({ up }) =>
		[...up.matchAll(/DELETE FROM permissions WHERE name = '([a-z_]+)'/g)].map(([, name]) => name)
	)
);

const added: Permission[] = ups.flatMap(({ file, up }) =>
	up
		.split(';')
		.filter((statement) => /INSERT INTO permissions\b/.test(statement))
		.flatMap((statement) => {
			const rows = [...statement.matchAll(ROW)];
			assert.ok(rows.length > 0, `${file} adds permissions this test cannot read`);
			return rows.map(([, name, description, resource_type, action]) => ({
				id: name,
				name,
				description,
				resource_type,
				action
			}));
		})
);
const catalogue = added.filter((p) => !removed.has(p.name));

test('every permission has a label for its row and its column', async (t) => {
	assert.ok(catalogue.length > 30, `only ${catalogue.length} permissions were read`);
	for (const p of catalogue) {
		await t.test(`${p.resource_type}:${p.action}`, () => {
			const { rows, columns } = permissionMatrix([p]);
			assert.notEqual(rows[0].label, p.resource_type, 'the row');
			assert.notEqual(columns[0].label, p.action, 'the column');
		});
	}
});

test('no two rows and no two columns share a label', () => {
	const { rows, columns } = permissionMatrix(catalogue);
	for (const labels of [rows.map((r) => r.label), columns.map((c) => c.label)]) {
		assert.equal(new Set(labels).size, labels.length, labels.join(', '));
	}
});
