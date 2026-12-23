import assert from 'node:assert/strict';
import { beforeEach, test } from 'node:test';
import { keepLink, takeLink, withoutLink } from './link.ts';

let kept: Map<string, string>;
beforeEach(() => {
	kept = new Map();
	Object.assign(globalThis, {
		sessionStorage: {
			getItem: (k: string) => kept.get(k) ?? null,
			setItem: (k: string, v: string) => void kept.set(k, v),
			removeItem: (k: string) => void kept.delete(k)
		}
	});
});

test('a linked conversation waits for the sign-in and opens once', () => {
	keepLink(' c1 ');
	keepLink(null);
	keepLink(' ');
	assert.equal(takeLink(), 'c1');
	assert.equal(takeLink(), '');
});

test('without storage the page still works', () => {
	const refuse = () => {
		throw new Error('refused');
	};
	Object.assign(globalThis, {
		sessionStorage: { getItem: refuse, setItem: refuse, removeItem: refuse }
	});
	keepLink('c1');
	assert.equal(takeLink(), '');
});

test('the address keeps everything but the link', () => {
	const at = (path: string) => withoutLink(new URL(path, 'https://marmot.example.com'));
	assert.equal(at('/?ask=c1'), '/');
	assert.equal(at('/discover?q=a%20b&ask=c1#top'), '/discover?q=a+b#top');
});
