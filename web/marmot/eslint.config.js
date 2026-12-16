import prettier from 'eslint-config-prettier';
import js from '@eslint/js';
import svelte from 'eslint-plugin-svelte';
import globals from 'globals';
import ts from 'typescript-eslint';
import i18next from 'eslint-plugin-i18next';
import noUntranslatedStrings from './eslint-rules/no-untranslated-strings.js';
import {
	buttonCaptionRule,
	iconNamesRule,
	inlineColourRule,
	onePrimaryRule,
	rawColourRule,
	rawLengthRule
} from './eslint-rules/design-system.js';
import betterTailwind from 'eslint-plugin-better-tailwindcss';
import plainTextParser from './eslint-rules/plain-text-parser.js';

// Local plugin housing Marmot-specific rules from ./eslint-rules.
const marmot = {
	rules: {
		'no-untranslated-strings': noUntranslatedStrings,
		'design-icon-names': iconNamesRule,
		'design-raw-colour': rawColourRule,
		'design-raw-length': rawLengthRule,
		'design-inline-colour': inlineColourRule,
		'design-one-primary': onePrimaryRule,
		'design-button-caption': buttonCaptionRule
	}
};

export default ts.config(
	js.configs.recommended,
	...ts.configs.recommended,
	...svelte.configs['flat/recommended'],
	prettier,
	...svelte.configs['flat/prettier'],
	{
		languageOptions: {
			globals: {
				...globals.browser,
				...globals.node
			}
		}
	},
	{
		// .svelte.ts/.svelte.js carry runes outside a component, so eslint-plugin-svelte routes them
		// through svelte-eslint-parser the same way it does .svelte files; it needs the same inner
		// TS parser wired up or type annotations in those files fail to parse.
		files: ['**/*.svelte', '**/*.svelte.ts', '**/*.svelte.js'],

		languageOptions: {
			parserOptions: {
				parser: ts.parser
			}
		}
	},
	{
		rules: {
			'@typescript-eslint/no-explicit-any': 'error',
			'svelte/no-at-html-tags': 'error',
			'svelte/infinite-reactive-loop': 'error',
			'svelte/no-immutable-reactive-statements': 'error',
			'svelte/no-dom-manipulating': 'error',
			'svelte/prefer-writable-derived': 'off',
			'svelte/no-reactive-functions': 'error',
			'@typescript-eslint/no-unused-vars': [
				'error',
				{
					argsIgnorePattern: '^_',
					varsIgnorePattern: '^_',
					caughtErrorsIgnorePattern: '^_|^e$|^err|^error'
				}
			],
			'no-empty': 'error',
			'no-case-declarations': 'error',
			'svelte/require-each-key': 'error',
			'svelte/no-navigation-without-resolve': 'error',
			'svelte/prefer-svelte-reactivity': 'error'
		}
	},
	{
		files: ['**/*.svelte'],
		plugins: { marmot },
		rules: {
			'marmot/no-untranslated-strings': 'error'
		}
	},
	{
		// Design-system checks (scripts/check-design-system.mjs); CSS goes through a parser that only keeps the text
		files: ['src/**/*.svelte', 'src/**/*.ts', 'src/**/*.css'],
		ignores: ['src/lib/paraglide/**', 'src/lib/icon-*', 'src/lib/schema/generated/**', '**/*.d.ts'],
		plugins: { marmot },
		rules: {
			'marmot/design-icon-names': 'error',
			'marmot/design-raw-colour': 'error',
			'marmot/design-raw-length': 'error',
			'marmot/design-inline-colour': 'error',
			'marmot/design-one-primary': 'warn',
			'marmot/design-button-caption': 'warn'
		}
	},
	{
		// R-DS-2: Tailwind classes come from the token preset, so arbitrary values (`bg-[#fff]`, `p-[13px]`) are refused. Existing ones are in eslint-suppressions.json, which can only shrink.
		files: ['src/**/*.svelte', 'src/**/*.ts'],
		ignores: ['src/lib/paraglide/**', 'src/lib/icon-*', 'src/lib/schema/generated/**', '**/*.d.ts'],
		plugins: { 'better-tailwindcss': betterTailwind },
		settings: { 'better-tailwindcss': { tailwindConfig: 'tailwind.config.js' } },
		rules: {
			'better-tailwindcss/no-restricted-classes': [
				'error',
				{
					restrict: [
						{
							pattern: '^(?:[\\w-]+:)*!?-?[\\w-]+-\\[[^\\]]+\\]$',
							message:
								'Arbitrary Tailwind value "$0": use a class from the token preset or a component from the library.'
						}
					]
				}
			]
		}
	},
	{
		// R-DS-1: the console builds on the published component library, so a native control or table in a page or component is a re-implementation. Each library element named here is already used across the console.
		files: ['src/**/*.svelte'],
		rules: {
			'svelte/no-restricted-html-elements': [
				'warn',
				{
					elements: ['button'],
					message: 'Use <mm-button> from the component library, not a native <button>.'
				},
				{
					elements: ['input'],
					message:
						'Use <mm-text-field>, <mm-search-field>, <mm-checkbox> or <mm-switch> from the component library, not a native <input>.'
				},
				{
					elements: ['select'],
					message: 'Use <mm-select> from the component library, not a native <select>.'
				},
				{
					elements: ['textarea'],
					message: 'Use <mm-textarea> from the component library, not a native <textarea>.'
				},
				{
					elements: ['dialog'],
					message:
						'Use <mm-dialog> or <mm-confirm-dialog> from the component library, not a native <dialog>.'
				},
				{
					elements: ['table'],
					message: 'Use <mm-data-table> from the component library, not a native <table>.'
				}
			]
		}
	},
	{
		files: ['src/**/*.css'],
		languageOptions: { parser: plainTextParser }
	},
	{
		// Hand-written TS only: the Paraglide output is generated and the icon bundles are data.
		files: ['src/**/*.ts'],
		ignores: ['src/lib/paraglide/**', 'src/lib/icon-*', '**/*.d.ts'],
		plugins: { i18next },
		rules: {
			'i18next/no-literal-string': 'warn'
		}
	},
	{
		// eslint-rules/fixtures hold deliberate violations; scripts/test-lint-rules.mjs lints them
		ignores: ['build/', '.svelte-kit/', 'dist/', 'src/lib/paraglide/', 'eslint-rules/fixtures/']
	}
);
