// What a query card calls a single value: the column's alias when it says what the value is, never an expression or a name a database made up.

// Names a database gives a column nobody named, such as count_star() in DuckDB, count in PostgreSQL or _col0 in Trino
const MADE_UP =
	/^(?:count|count_star|sum|avg|min|max|value|result|expr\$?\d*|_?col\d*|_?c\d+|f\d+_?|column\d*|\?column\?)$/i;

/** The label under a single figure: "closed_carts" reads "Closed carts". Empty when the column is an expression or a made-up name, for the caller's "Result". */
export function figureLabel(column: string | undefined): string {
	const name = (column ?? '').trim();
	if (!/^[\p{L}_][\p{L}\p{N}_ ]*$/u.test(name) || MADE_UP.test(name)) return '';
	const words = name
		.replace(/(\p{Ll})(\p{Lu})/gu, (_, a: string, b: string) => `${a} ${b.toLocaleLowerCase()}`)
		.replace(/_+/g, ' ')
		.replace(/\s+/g, ' ')
		.trim();
	return words ? words[0].toLocaleUpperCase() + words.slice(1) : '';
}

/** How the model asked for a single value to be shown, as the server passes it on. */
export type FigureFormat = 'currency' | 'percent' | 'count' | 'number' | 'duration' | 'date';

/** What tells a column that holds money apart, when the model gave no format */
const MONEY = /usd|cost|amount|spend|price/i;

/** Columns whose whole numbers are names rather than amounts, such as an id or a year, and read wrong grouped */
const IDENTIFIER =
	/(?:^|_)(?:id|year|code|zip|postcode|phone|port|version)$|(?<=\p{Ll})(?:Id|Year|Code)$/u;

/** A value this small, absolutely or beside the largest in its column, is the residue of floating point arithmetic, such as credits netted off against usage, and reads as 0. */
const NOISE = 1e-9;

/** A number as a database writes it, with or without a fraction or an exponent. An exponent carries its sign, as every driver writes one, so an id such as 123e4567 is text */
const NUMERIC = /^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$/;

/** Units Intl.NumberFormat can spell out in the person's language, by the short names a model writes */
const INTL_UNITS: Record<string, string> = {
	ms: 'millisecond',
	s: 'second',
	sec: 'second',
	min: 'minute',
	h: 'hour',
	d: 'day',
	B: 'byte',
	KB: 'kilobyte',
	MB: 'megabyte',
	GB: 'gigabyte',
	TB: 'terabyte',
	'%': 'percent'
};

export interface CellFormat {
	/** The locale a date is written in, when it is a regional form of the one numbers are, such as en-GB beside en */
	dateLocale?: string;
	/** The column's name, for the money heuristic when format is absent */
	column?: string;
	format?: FigureFormat;
	unit?: string;
	/** The largest absolute value in the column, so noise is judged against its neighbours */
	scale?: number;
	/** Shorten a large figure, such as $12K for 12,400 dollars, as an axis label is */
	compact?: boolean;
}

/** The card's own fields a cell's format comes from */
interface CardDisplay {
	columns: string[];
	format?: FigureFormat;
	unit?: string;
	chart?: { y: string };
}

/**
 * How a card shows a column: the format and unit the model gave apply to its value column, the one its chart draws or its
 * single value; every column of days reads as dates. The server works out the figures the model reads the same way
 * (internal/core/assistant/querycard.go, cardDisplay).
 */
export function cardCellFormat(
	card: CardDisplay,
	column: number,
	cells: (string | undefined)[]
): CellFormat {
	const name = card.columns[column];
	const value = card.chart ? card.chart.y : card.columns.length === 1 ? card.columns[0] : undefined;
	const own = name !== undefined && name === value;
	return {
		column: name,
		format: (own ? card.format : undefined) ?? columnFormat(cells),
		unit: own ? card.unit : undefined,
		scale: columnScale(cells)
	};
}

/**
 * Whether a cell is shown as money, to the cent: when the model said currency, or gave a currency as its unit without
 * saying the value is something else, and otherwise when the column's name says money and the value is not whole.
 * The server decides the same way for the figures the model reads (querycard.go, cardDisplay.money).
 */
function isMoney(text: string, opts: CellFormat): boolean {
	const { format, unit } = opts;
	if (format === 'currency') return true;
	if (format !== undefined && format !== 'number') return false;
	if (currencyCode(unit)) return true;
	return format === undefined && MONEY.test(opts.column ?? '') && !/^[-+]?\d+$/.test(text);
}

/** The largest absolute numeric value among cells, for CellFormat.scale */
export function columnScale(cells: (string | undefined)[]): number {
	let max = 0;
	for (const cell of cells) {
		const raw = (cell ?? '').trim();
		if (NUMERIC.test(raw)) max = Math.max(max, Math.abs(Number(raw)));
	}
	return max;
}

// A day as a driver hands it over: a date, or midnight UTC, as ClickHouse gives a Date
const DAY = /^\d{4}-\d{2}-\d{2}(?:[T ]00:00(?::00(?:\.0+)?)?(?:Z|\+00:?00)?)?$/;

/** A table column's format: date when every value in it is a day, which reads better as one than as midnight UTC */
export function columnFormat(cells: (string | undefined)[]): FigureFormat | undefined {
	const values = cells.map((c) => (c ?? '').trim()).filter((c) => c !== '');
	return values.length > 0 && values.every((v) => DAY.test(v)) ? 'date' : undefined;
}

/**
 * A cell as the card shows it, in the person's locale: grouped thousands, no scientific notation for everyday sizes, money to the cent, noise as 0.
 * Integers stay integers, however big. A float is rounded to six significant digits or two decimals, whichever keeps more, and one that is very large or very small is written in scientific notation.
 * Anything that is not a number, and a date the model marked, comes back as written, or as a date in the locale.
 * The caller keeps the raw value for a tooltip, since this rounds.
 */
export function formatCell(raw: string | undefined, locale: string, opts: CellFormat = {}): string {
	const text = (raw ?? '').trim();
	const { format, unit } = opts;
	if (format === 'date') return formatDateCell(text, opts.dateLocale ?? locale);
	if (!NUMERIC.test(text)) return text;

	const money = isMoney(text, opts);
	if (/^[-+]?\d+$/.test(text) && format !== 'percent' && !money) {
		if (format === undefined && IDENTIFIER.test(opts.column ?? '')) return text;
		// Integers are exact, beyond what a double holds too
		const whole = BigInt(text);
		return withUnit(new Intl.NumberFormat(locale).format(whole), unit, locale, whole);
	}

	let n = Number(text);
	if (!Number.isFinite(n)) return text;
	if (isNoise(n, opts.scale)) n = 0;

	if (money) {
		// Anything under half a cent, such as credits netted off against usage, is $0.00, never a figure in scientific notation
		const currency = currencyCode(unit) ?? (/usd/i.test(opts.column ?? '') ? 'USD' : undefined);
		const cents = Math.round(n * 100) / 100 || 0;
		const short = opts.compact && Math.abs(cents) >= 1000;
		const digits: Intl.NumberFormatOptions = short
			? { notation: 'compact', maximumFractionDigits: 1 }
			: { minimumFractionDigits: 2, maximumFractionDigits: 2 };
		if (currency)
			return new Intl.NumberFormat(locale, { style: 'currency', currency, ...digits }).format(
				cents
			);
		const plain = new Intl.NumberFormat(locale, digits).format(cents);
		return unit && !currencyCode(unit) ? `${plain} ${unit}` : plain;
	}
	if (format === 'percent') {
		return new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 2 }).format(
			Math.abs(n) < 5e-7 ? 0 : n
		);
	}
	if (format === 'count' && Number.isInteger(n)) {
		return new Intl.NumberFormat(locale).format(n);
	}
	return withUnit(plainNumber(n, locale), unit, locale, n);
}

/** Whether a float is the residue of floating point arithmetic, absolutely or beside the largest value in its column */
function isNoise(n: number, scale = 0): boolean {
	return Math.abs(n) < NOISE || Math.abs(n) < NOISE * scale;
}

/**
 * A float rounded as the card shows it, with noise as 0. The server rounds the figures the model reads by the same rule
 * (internal/core/assistant/querycard.go, cleanFigures), and both test against internal/core/assistant/testdata/figures.json:
 * under 1e-6 or from 1e15 up, 4 significant digits; from 1e12 up, a whole number; from 1e4 up, two decimals, since it may be money under any name; otherwise 6 significant digits; half away from zero.
 */
export function roundFigure(n: number, scale = 0): number {
	if (isNoise(n, scale)) return 0;
	const abs = Math.abs(n);
	if (abs >= 1e15 || abs < 1e-6) return Number(n.toPrecision(4)) || 0;
	if (abs >= 1e12) return Math.sign(n) * Math.round(abs) || 0;
	if (abs >= 1e4) return Number(n.toPrecision(String(Math.trunc(abs)).length + 2));
	return Number(n.toPrecision(6)) || 0;
}

/** How a float is shown once rounded: scientific notation when very large or very small, which is clearer there */
function numberOptions(n: number): { value: number; options: Intl.NumberFormatOptions } {
	const abs = Math.abs(n);
	const value = roundFigure(n);
	if (abs !== 0 && (abs >= 1e15 || abs < 1e-6))
		return { value, options: { notation: 'scientific', maximumSignificantDigits: 4 } };
	if (abs >= 1e12) return { value, options: { maximumFractionDigits: 0 } };
	return { value, options: { maximumFractionDigits: 20 } };
}

function plainNumber(n: number, locale: string): string {
	const { value, options } = numberOptions(n);
	return new Intl.NumberFormat(locale, options).format(value);
}

/** text with its unit: spelled out in the locale where Intl knows the unit, such as "5 ms", otherwise written after the number */
function withUnit(
	text: string,
	unit: string | undefined,
	locale: string,
	value: number | bigint
): string {
	if (!unit) return text;
	const intl = INTL_UNITS[unit];
	if (intl) {
		try {
			if (typeof value === 'bigint')
				return new Intl.NumberFormat(locale, { style: 'unit', unit: intl }).format(value);
			const { value: rounded, options } = numberOptions(value);
			return new Intl.NumberFormat(locale, { ...options, style: 'unit', unit: intl }).format(
				rounded
			);
		} catch {
			// An engine without the unit: the number and the unit as written
		}
	}
	return `${text} ${unit}`;
}

/** The ISO 4217 codes a unit may name a currency by; the server holds the same list (internal/core/assistant/querycard.go), and figures.json holds both to it */
export const CURRENCIES: readonly string[] =
	'AED AFN ALL AMD ANG AOA ARS AUD AWG AZN BAM BBD BDT BGN BHD BIF BMD BND BOB BRL BSD BTN BWP BYN BZD CAD CDF CHF CLP CNY COP CRC CUC CUP CVE CZK DJF DKK DOP DZD EGP ERN ETB EUR FJD FKP GBP GEL GHS GIP GMD GNF GTQ GYD HKD HNL HRK HTG HUF IDR ILS INR IQD IRR ISK JMD JOD JPY KES KGS KHR KMF KPW KRW KWD KYD KZT LAK LBP LKR LRD LSL LYD MAD MDL MGA MKD MMK MNT MOP MRU MUR MVR MWK MXN MYR MZN NAD NGN NIO NOK NPR NZD OMR PAB PEN PGK PHP PKR PLN PYG QAR RON RSD RUB RWF SAR SBD SCR SDG SEK SGD SHP SLE SLL SOS SRD SSP STN SVC SYP SZL THB TJS TMT TND TOP TRY TTD TWD TZS UAH UGX USD UYU UZS VES VND VUV WST XAF XCD XCG XDR XOF XPF XSU YER ZAR ZMW ZWG ZWL'.split(
		' '
	);

/** unit as a currency, such as USD for usd, or undefined for a measure such as min or kWh */
export function currencyCode(unit: string | undefined): string | undefined {
	const code = unit?.toUpperCase();
	return code && code.length === 3 && CURRENCIES.includes(code) ? code : undefined;
}

/** An ISO date, or date and time, in the locale; anything else as written */
function formatDateCell(text: string, locale: string): string {
	// A date column some drivers hand over as midnight UTC, such as ClickHouse's Date, is still a date
	const day = /^(\d{4}-\d{2}-\d{2})[T ]00:00(?::00(?:\.0+)?)?(?:Z|\+00:?00)?$/.exec(text)?.[1];
	if (day) text = day;
	if (/^\d{4}-\d{2}-\d{2}$/.test(text)) {
		const d = new Date(`${text}T00:00:00Z`);
		if (!Number.isNaN(d.getTime()))
			return d.toLocaleDateString(locale, {
				year: 'numeric',
				month: 'short',
				day: 'numeric',
				timeZone: 'UTC'
			});
	}
	if (/^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}/.test(text)) {
		const d = new Date(text.replace(' ', 'T'));
		if (!Number.isNaN(d.getTime()))
			return d.toLocaleString(locale, {
				year: 'numeric',
				month: 'short',
				day: 'numeric',
				hour: '2-digit',
				minute: '2-digit'
			});
	}
	return text;
}

/** The most characters a single value has to read as one figure, about a line of the panel at that size */
const FIGURE_LENGTH = 24;

/** Whether a single value is short enough to show as a figure rather than as text */
export function readsAsFigure(text: string): boolean {
	return [...text].length <= FIGURE_LENGTH;
}
