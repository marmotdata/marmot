export type KpiTrend = 'good' | 'bad' | 'neutral';

/** Whether a change is good news, given what a rise means for the metric. */
export function trendOf(delta: number | undefined, rise: 'good' | 'bad'): KpiTrend {
	if (!delta) return 'neutral';
	return delta > 0 === (rise === 'good') ? 'good' : 'bad';
}

const MIN_POINTS = 6;

/** Change between the halves of a series in whole percent; undefined when there is too little to compare. */
export function halfChange(values: number[]): number | undefined {
	if (values.length < MIN_POINTS) return undefined;
	const half = Math.floor(values.length / 2);
	const sum = (part: number[]) => part.reduce((n, v) => n + v, 0);
	const before = sum(values.slice(0, half));
	const after = sum(values.slice(-half));
	if (before <= 0) return undefined;
	return Math.round(((after - before) / before) * 100) || undefined;
}
