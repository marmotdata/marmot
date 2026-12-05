/**
 * Hands ESLint a file it cannot parse (CSS) as an empty program, so rules that read the raw source
 * text, such as the design-system checks, can still run on it.
 */
export default {
	meta: { name: 'marmot-plain-text' },
	parseForESLint(code) {
		const lines = code.split('\n');
		const end = { line: lines.length, column: lines[lines.length - 1].length };
		return {
			ast: {
				type: 'Program',
				body: [],
				sourceType: 'module',
				range: [0, code.length],
				loc: { start: { line: 1, column: 0 }, end },
				tokens: [],
				comments: []
			},
			visitorKeys: { Program: ['body'] }
		};
	}
};
